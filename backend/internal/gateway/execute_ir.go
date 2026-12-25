package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/gateway/cassette"
	"github.com/ak/aid/backend/internal/gateway/dialect"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/gateway/repair"
	"github.com/ak/aid/backend/internal/gateway/scheduler"
	"github.com/ak/aid/backend/internal/store"
)

// Scanner returns the configured fail-closed secret scanner so Plane 2 can
// scrub ADK events and artifacts before writing them to disk (INV-4).
func (s *Service) Scanner() *guard.Scanner {
	return s.scanner
}

// ExecuteIR runs a Plane 2 canonical IR request directly through Plane 1's
// middleware chain (guardrails, prefix hash, sticky VRAM scheduler, failover,
// bounded streaming repair FSM, SQLite trace, and event broker) with zero
// loopback HTTP hop and zero ADK dependency (INV-1).
func (s *Service) ExecuteIR(ctx context.Context, req *ir.Request) iter.Seq2[ir.StreamEvent, error] {
	return func(yield func(ir.StreamEvent, error) bool) {
		if req == nil {
			yield(ir.StreamEvent{}, fmt.Errorf("gateway.ExecuteIR: nil request"))
			return
		}
		started := time.Now()
		traceID := req.TraceID
		if traceID == "" {
			traceID = newTraceID()
		}
		callerTag := req.CallerTag
		if callerTag == "" {
			callerTag = "adk-internal"
		}
		sessionID := req.SessionID

		clone := *req
		clone.TraceID = traceID
		clone.CallerTag = callerTag
		clone.PrefixHash, clone.SystemToolsHash = ir.ComputePrefixHashes(clone.System, clone.Tools, clone.Messages)
		kvStatus := s.prefixes.Classify(sessionID, clone.PrefixHash, clone.SystemToolsHash)

		cfg := s.configSnapshot()
		s.mu.RLock()
		scanner := s.scanner
		s.mu.RUnlock()
		var revMap *guard.ReversibleMap
		if cfg.Guardrails.ReversibleMemoryMap && cfg.Guardrails.SecretMode == "redact" {
			revMap = guard.NewReversibleMap()
		}

		// Serialize to inspect/scrub secrets before dispatch (fail-closed).
		rawIR, err := json.Marshal(&clone)
		if err != nil {
			yield(ir.StreamEvent{}, fmt.Errorf("marshal ir request: %w", err))
			return
		}
		safeStr, hits, blocked, err := scanner.ScanAndTransform(string(rawIR), revMap)
		if err != nil {
			yield(ir.StreamEvent{}, fmt.Errorf("guardrail error: %w", err))
			return
		}
		if blocked {
			yield(ir.StreamEvent{}, fmt.Errorf("request blocked by secret guardrail"))
			return
		}
		redactionCount := int64(0)
		for _, h := range hits {
			redactionCount += int64(h.Count)
		}
		if err := json.Unmarshal([]byte(safeStr), &clone); err != nil {
			yield(ir.StreamEvent{}, fmt.Errorf("unmarshal scrubbed ir request: %w", err))
			return
		}
		scrubReqPreview, _, err := scanner.ScrubBytes([]byte(safeStr))
		if err != nil {
			yield(ir.StreamEvent{}, fmt.Errorf("scrub request preview: %w", err))
			return
		}

		ctxTokens := len(rawIR) / 4
		if ctxTokens < 1 {
			ctxTokens = 1
		}
		candidates, routeErr := s.resolveCandidatesFor(routeContext{
			RequestedModel: clone.Model,
			HasTools:       len(clone.Tools) > 0,
			ContextTokens:  ctxTokens,
			Endpoint:       "ir",
		})
		if routeErr != nil {
			yield(ir.StreamEvent{}, routeErr)
			return
		}
		if len(candidates) == 0 {
			yield(ir.StreamEvent{}, fmt.Errorf("no route or lane for model %q", clone.Model))
			return
		}
		candidates, err = s.enforceBudget(ctx, sessionID, candidates)
		if err != nil {
			yield(ir.StreamEvent{}, err)
			return
		}

		s.publish("proxy.trace.started", traceID, sessionID, "", map[string]any{
			"trace_id":         traceID,
			"caller_tag":       callerTag,
			"model_requested":  clone.Model,
			"kv_prefix_status": kvStatus,
			"ingress_dialect":  "ir",
		})

		var upstreamResp *http.Response
		var chosen routeCandidate
		var chosenBody []byte
		var egress ir.Dialect
		var fallbackHops int64
		var activeLease *scheduler.Lease
		var lastErr error

		for idx, cand := range candidates {
			if ctx.Err() != nil {
				yield(ir.StreamEvent{}, ctx.Err())
				return
			}
			egress = driverDialect(cand.laneCfg.Driver, ir.DialectOpenAIChat)
			reqForCand := clone
			reqForCand.Model = cand.model
			var upstreamBody []byte
			switch egress {
			case ir.DialectAnthropic:
				upstreamBody, err = dialect.EncodeAnthropicRequest(&reqForCand)
			case ir.DialectGemini:
				upstreamBody, err = dialect.EncodeGeminiRequest(&reqForCand)
			default:
				var cachePrompt *bool
				var slotID *int
				if cand.laneCfg.Driver == "llamacpp" {
					cp := cand.laneCfg.CachePrompt
					cachePrompt = &cp
					if cand.laneCfg.SlotAffinity {
						id := ir.SlotAffinityID(sessionID, cand.laneCfg.SlotCount)
						slotID = &id
					}
				}
				upstreamBody, err = dialect.EncodeOpenAIChatRequest(&reqForCand, cachePrompt, slotID)
			}
			if err != nil {
				lastErr = err
				continue
			}

			attempts := cand.laneCfg.Retries.MaxAttempts
			if attempts < 1 {
				attempts = 1
			}
			var ok bool
			for attempt := 0; attempt < attempts; attempt++ {
				if ctx.Err() != nil {
					yield(ir.StreamEvent{}, ctx.Err())
					return
				}
				lease, acqErr := s.scheduler.Acquire(ctx, cand.laneName, cand.model)
				if acqErr != nil {
					if ctx.Err() != nil {
						yield(ir.StreamEvent{}, ctx.Err())
						return
					}
					lastErr = acqErr
					break
				}
				endpoint := strings.TrimRight(cand.laneCfg.BaseURL, "/") + egressPath(egress, cand.model, clone.Stream)
				upReq, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(upstreamBody))
				if reqErr != nil {
					lease.Release(false)
					lastErr = reqErr
					break
				}
				upReq.Header.Set("Content-Type", "application/json")
				applyAuthHeader(upReq, cand.laneCfg)
				resp, doErr := s.httpClient.Do(upReq)
				if ctx.Err() != nil {
					if resp != nil && resp.Body != nil {
						_ = resp.Body.Close()
					}
					// Caller cancellation must not trip the circuit breaker.
					lease.Release(true)
					yield(ir.StreamEvent{}, ctx.Err())
					return
				}
				if doErr != nil || resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
					if doErr != nil {
						lastErr = doErr
					} else {
						b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
						_ = resp.Body.Close()
						lastErr = fmt.Errorf("upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
					}
					lease.Release(false)
					if attempt+1 < attempts && cand.laneCfg.Retries.BackoffBase > 0 {
						select {
						case <-ctx.Done():
							yield(ir.StreamEvent{}, ctx.Err())
							return
						case <-time.After(cand.laneCfg.Retries.BackoffBase * time.Duration(1<<attempt)):
						}
					}
					continue
				}
				upstreamResp = resp
				chosen = cand
				chosenBody = upstreamBody
				activeLease = lease
				fallbackHops = int64(idx)
				ok = true
				break
			}
			if ok {
				break
			}
		}

		if upstreamResp == nil {
			msg := "all lanes failed"
			if lastErr != nil {
				msg = lastErr.Error()
			}
			s.persistTrace(store.ProxyTraceRecord{
				TraceID:        traceID,
				SessionID:      sessionID,
				CallerTag:      callerTag,
				Mode:           "proxy",
				IngressDialect: "ir",
				EgressDialect:  string(egress),
				Lane:           candidates[0].laneName,
				ModelRequested: clone.Model,
				PrefixHash:     clone.PrefixHash,
				KVPrefixStatus: kvStatus,
				StatusCode:     http.StatusBadGateway,
				RepairsJSON:    "[]",
				RedactionCount: redactionCount,
				FallbackHops:   int64(len(candidates) - 1),
				CreatedAtNS:    started.UnixNano(),
			}, nil, "", "", string(scrubReqPreview), msg, nil)
			yield(ir.StreamEvent{}, fmt.Errorf("%s", msg))
			return
		}
		closeActiveUpstream := func(healthy bool) {
			if upstreamResp != nil {
				_ = upstreamResp.Body.Close()
				upstreamResp = nil
			}
			if activeLease != nil {
				activeLease.Release(healthy)
				activeLease = nil
			}
		}
		defer func() {
			healthy := true
			if upstreamResp != nil {
				healthy = upstreamResp.StatusCode < 500
			}
			closeActiveUpstream(healthy)
		}()

		if upstreamResp.StatusCode >= 400 {
			b, _ := io.ReadAll(io.LimitReader(upstreamResp.Body, 4096))
			yield(ir.StreamEvent{}, fmt.Errorf("upstream status %d: %s", upstreamResp.StatusCode, strings.TrimSpace(string(b))))
			return
		}

		retryEnabled := cfg.Guardrails.RetryOnMalformedTool && len(clone.Tools) > 0
		var thinkingBuf, textBuf strings.Builder
		var toolCalls []ir.ToolCall
		var recordedChunks []cassette.SSEChunk
		var usage ir.UsageMetrics
		var ttftMS float64
		var repairs []string
		var rawPrev, repPrev string
		var attempt0RawPrev, attempt0SourceKind, attempt0Reason string
		var retrySkippedPublished bool
		emittedToolCalls := 0
		doneEmitted := false
		stopped := false
		finalStatusCode := upstreamResp.StatusCode

		failRetryDouble := func(reason, sourceKind string) {
			closeActiveUpstream(true)
			repairs = appendUniqueTag(repairs, "malformed_tool_retry_failed")
			repJSON, _ := json.Marshal(repairs)
			s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
				"trace_id":    traceID,
				"lane":        chosen.laneName,
				"model":       chosen.model,
				"attempt":     1,
				"source_kind": sourceKind,
				"reason":      reason,
				"outcome":     "failed",
			})
			s.persistTrace(store.ProxyTraceRecord{
				TraceID:        traceID,
				SessionID:      sessionID,
				CallerTag:      callerTag,
				Mode:           "proxy",
				IngressDialect: "ir",
				EgressDialect:  string(egress),
				Lane:           chosen.laneName,
				ModelRequested: clone.Model,
				ModelServed:    chosen.model,
				PrefixHash:     clone.PrefixHash,
				KVPrefixStatus: kvStatus,
				StatusCode:     http.StatusBadGateway,
				RepairsJSON:    string(repJSON),
				RedactionCount: redactionCount,
				FallbackHops:   fallbackHops,
				CreatedAtNS:    started.UnixNano(),
			}, repairs, attempt0RawPrev, "", string(scrubReqPreview), reason, nil)
			yield(ir.StreamEvent{}, fmt.Errorf("malformed_tool_retry_failed: %s", reason))
		}

		isSSE := strings.Contains(upstreamResp.Header.Get("Content-Type"), "text/event-stream")
		if clone.Stream && isSSE {
			for attempt := 0; attempt <= 1; attempt++ {
				fsm := repair.NewFSM(repair.Options{
					MaxRepairBufferBytes:        cfg.Guardrails.MaxRepairBufferBytes,
					TagLookaheadBytes:           cfg.Guardrails.TagLookaheadBytes,
					DeclaredTools:               clone.Tools,
					CaptureMalformedOnZeroFlush: retryEnabled,
				})
				recordedChunks = nil
				var malformed *repair.MalformedToolAttempt
				isStructuredFailure := false

				emit := func(ev ir.StreamEvent) bool {
					if ev.Type == ir.EventToolCall && ev.ToolCall != nil && retryEnabled {
						repairedTC, valTags, valErr := repair.ValidateToolCall(*ev.ToolCall, clone.Tools)
						if valErr != nil {
							rawTC := formatRawToolCall(ev.ToolCall)
							if attempt == 0 && fsm.FlushedUserBytes() == 0 && emittedToolCalls == 0 && !doneEmitted {
								malformed = &repair.MalformedToolAttempt{
									Raw:        rawTC,
									SourceKind: "structured_tool_call",
									Reason:     valErr.Error(),
								}
								isStructuredFailure = true
								return false
							}
							if attempt == 1 {
								malformed = &repair.MalformedToolAttempt{
									Raw:        rawTC,
									SourceKind: "structured_tool_call",
									Reason:     valErr.Error(),
								}
								return false
							}
							repairs = appendUniqueTag(repairs, "malformed_tool_unretryable")
							if !retrySkippedPublished {
								retrySkippedPublished = true
								s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
									"trace_id":    traceID,
									"lane":        chosen.laneName,
									"model":       chosen.model,
									"attempt":     0,
									"source_kind": "structured_tool_call",
									"reason":      valErr.Error(),
									"outcome":     "skipped_emitted_output",
								})
							}
							ev = ir.StreamEvent{Type: ir.EventTextDelta, Text: rawTC}
						} else {
							*ev.ToolCall = repairedTC
							for _, t := range valTags {
								repairs = appendUniqueTag(repairs, t)
							}
						}
					}
					if ttftMS == 0 && (ev.Type == ir.EventTextDelta || ev.Type == ir.EventThinkingDelta || ev.Type == ir.EventToolCall) {
						ttftMS = float64(time.Since(started).Microseconds()) / 1000.0
					}
					switch ev.Type {
					case ir.EventThinkingDelta:
						thinkingBuf.WriteString(ev.Text)
						ev.Text = revMap.Restore(ev.Text)
					case ir.EventTextDelta:
						textBuf.WriteString(ev.Text)
						ev.Text = revMap.Restore(ev.Text)
					case ir.EventToolCall:
						if ev.ToolCall != nil {
							emittedToolCalls++
							fsm.MarkOutputEmitted()
							ev.ToolCall.Arguments = json.RawMessage(revMap.Restore(string(ev.ToolCall.Arguments)))
							toolCalls = append(toolCalls, *ev.ToolCall)
						}
					case ir.EventUsage:
						if ev.Usage != nil {
							usage = *ev.Usage
						}
					case ir.EventDone:
						doneEmitted = true
					}
					if !yield(ev, nil) {
						stopped = true
						return false
					}
					return true
				}

				scanner := bufio.NewScanner(upstreamResp.Body)
				scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
				oaiParser := dialect.NewOpenAIStreamParser()
				var eventName string
				var seq int
				lastAt := started
				for scanner.Scan() && !stopped && malformed == nil {
					line := scanner.Text()
					if strings.HasPrefix(line, "event: ") {
						eventName = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
						continue
					}
					if !strings.HasPrefix(line, "data: ") {
						continue
					}
					data := strings.TrimPrefix(line, "data: ")
					now := time.Now()
					recordedChunks = append(recordedChunks, cassette.SSEChunk{
						Type:    "sse_chunk",
						Seq:     seq,
						DeltaMS: now.Sub(lastAt).Milliseconds(),
						Raw:     "data: " + data + "\n\n",
					})
					seq++
					lastAt = now

					evs := parseDialectSSEEvents(egress, eventName, data, oaiParser)
					for _, ev := range evs {
						if ev.Type == ir.EventTextDelta {
							for _, pe := range fsm.Feed(ev.Text) {
								if !emit(pe) {
									break
								}
							}
							if !stopped && malformed == nil {
								if mt, ok := fsm.MalformedTool(); ok {
									malformed = &mt
									break
								}
							}
						} else if ev.Type == ir.EventDone {
							for _, pe := range fsm.Flush() {
								if !emit(pe) {
									break
								}
							}
							if !stopped && malformed == nil {
								if mt, ok := fsm.MalformedTool(); ok {
									malformed = &mt
									break
								}
								emit(ev)
							}
						} else {
							emit(ev)
						}
						if stopped || malformed != nil {
							break
						}
					}
					eventName = ""
				}
				if ctx.Err() != nil {
					yield(ir.StreamEvent{}, ctx.Err())
					return
				}
				if !stopped && malformed == nil {
					for _, ev := range oaiParser.Flush() {
						if ev.Type == ir.EventDone {
							for _, pe := range fsm.Flush() {
								if !emit(pe) {
									break
								}
							}
							if !stopped && malformed == nil {
								if mt, ok := fsm.MalformedTool(); ok {
									malformed = &mt
									break
								}
							}
						}
						if !stopped && malformed == nil {
							emit(ev)
						}
						if stopped || malformed != nil {
							break
						}
					}
				}
				if !stopped && malformed == nil {
					for _, pe := range fsm.Flush() {
						if !emit(pe) {
							break
						}
					}
				}
				if !stopped && malformed == nil {
					if mt, ok := fsm.MalformedTool(); ok {
						malformed = &mt
					}
				}

				for _, rTag := range fsm.Repairs() {
					repairs = appendUniqueTag(repairs, rTag)
				}
				if p := fsm.Previews(); len(p) > 0 && (attempt == 1 || rawPrev == "") {
					if attempt == 0 {
						rawPrev = p[0].Raw
					}
					repPrev = p[0].Repaired
				}
				if attempt == 0 && !retrySkippedPublished && retryEnabled && slices.Contains(fsm.Repairs(), "malformed_tool_unretryable") {
					retrySkippedPublished = true
					s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
						"trace_id":    traceID,
						"lane":        chosen.laneName,
						"model":       chosen.model,
						"attempt":     0,
						"source_kind": "text_tool_call",
						"reason":      "malformed tool call observed after user bytes flushed",
						"outcome":     "skipped_emitted_output",
					})
				}

				if stopped {
					break
				}
				if attempt == 1 && (malformed != nil || slices.Contains(fsm.Repairs(), "malformed_tool_unretryable")) {
					reason := "malformed tool call on retry"
					if malformed != nil {
						reason = malformed.Reason
					}
					failRetryDouble(reason, attempt0SourceKind)
					return
				}
				if malformed != nil {
					if attempt == 0 {
						if retryEnabled && fsm.FlushedUserBytes() == 0 && emittedToolCalls == 0 && !doneEmitted {
							attempt0RawPrev = malformed.Raw
							attempt0SourceKind = malformed.SourceKind
							attempt0Reason = malformed.Reason
							closeActiveUpstream(true)
							retryBody, rbErr := dialect.BuildConstrainedRetryBody(chosenBody, &clone, egress, chosen.laneCfg.Driver, !isStructuredFailure)
							if rbErr != nil {
								failRetryDouble(rbErr.Error(), malformed.SourceKind)
								return
							}
							retryResp, retryLease, rErr := s.acquireAndPostRetry(ctx, nil, chosen, egress, egress, retryBody, true)
							if rErr != nil {
								if ctx.Err() != nil {
									yield(ir.StreamEvent{}, ctx.Err())
									return
								}
								failRetryDouble(rErr.Error(), malformed.SourceKind)
								return
							}
							upstreamResp = retryResp
							activeLease = retryLease
							finalStatusCode = retryResp.StatusCode
							continue
						}
						repairs = appendUniqueTag(repairs, "malformed_tool_unretryable")
						if !retrySkippedPublished && retryEnabled {
							retrySkippedPublished = true
							s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
								"trace_id":    traceID,
								"lane":        chosen.laneName,
								"model":       chosen.model,
								"attempt":     0,
								"source_kind": malformed.SourceKind,
								"reason":      malformed.Reason,
								"outcome":     "skipped_emitted_output",
							})
						}
						emit(ir.StreamEvent{Type: ir.EventTextDelta, Text: malformed.Raw})
					}
				}
				if attempt == 1 {
					repairs = appendUniqueTag(repairs, "malformed_tool_retry")
					rawPrev = attempt0RawPrev
					if repPrev == "" && len(toolCalls) > 0 {
						b, _ := json.Marshal(toolCalls[0])
						repPrev = string(b)
					}
					s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
						"trace_id":    traceID,
						"lane":        chosen.laneName,
						"model":       chosen.model,
						"attempt":     1,
						"source_kind": attempt0SourceKind,
						"reason":      attempt0Reason,
						"outcome":     "succeeded",
					})
				}
				break
			}
		} else {
			for attempt := 0; attempt <= 1; attempt++ {
				rawResp, _ := io.ReadAll(io.LimitReader(upstreamResp.Body, 16<<20))
				if ctx.Err() != nil {
					yield(ir.StreamEvent{}, ctx.Err())
					return
				}
				recordedChunks = []cassette.SSEChunk{{
					Type:    "sse_chunk",
					Seq:     0,
					DeltaMS: time.Since(started).Milliseconds(),
					Raw:     string(rawResp),
				}}
				if ttftMS == 0 {
					ttftMS = float64(time.Since(started).Microseconds()) / 1000.0
				}
				res := extractNonStreamResponse(rawResp, egress)
				usage = res.Usage
				fsm := repair.NewFSM(repair.Options{
					MaxRepairBufferBytes:        cfg.Guardrails.MaxRepairBufferBytes,
					TagLookaheadBytes:           cfg.Guardrails.TagLookaheadBytes,
					DeclaredTools:               clone.Tools,
					CaptureMalformedOnZeroFlush: retryEnabled,
				})
				var malformed *repair.MalformedToolAttempt
				isStructuredFailure := false
				var fsmEvents []ir.StreamEvent
				var validCalls []ir.ToolCall
				var invalidStructuredRaw []string
				for _, ev := range append(fsm.Feed(res.Text), fsm.Flush()...) {
					fsmEvents = append(fsmEvents, ev)
					if ev.Type == ir.EventToolCall && ev.ToolCall != nil {
						validCalls = append(validCalls, *ev.ToolCall)
					}
				}
				if mt, ok := fsm.MalformedTool(); ok {
					malformed = &mt
				}
				if retryEnabled {
					for _, tc := range res.ToolCalls {
						repairedTC, valTags, valErr := repair.ValidateToolCall(tc, clone.Tools)
						if valErr != nil {
							rawTC := formatRawToolCall(&tc)
							invalidStructuredRaw = append(invalidStructuredRaw, rawTC)
							if malformed == nil {
								malformed = &repair.MalformedToolAttempt{
									Raw:        rawTC,
									SourceKind: "structured_tool_call",
									Reason:     valErr.Error(),
								}
								isStructuredFailure = true
							}
							continue
						}
						for _, t := range valTags {
							repairs = appendUniqueTag(repairs, t)
						}
						validCalls = append(validCalls, repairedTC)
					}
				} else {
					validCalls = append(validCalls, res.ToolCalls...)
				}
				for _, rTag := range fsm.Repairs() {
					repairs = appendUniqueTag(repairs, rTag)
				}
				if p := fsm.Previews(); len(p) > 0 {
					if attempt == 0 {
						rawPrev = p[0].Raw
					}
					repPrev = p[0].Repaired
				}
				if attempt == 0 && !retrySkippedPublished && retryEnabled && slices.Contains(fsm.Repairs(), "malformed_tool_unretryable") {
					retrySkippedPublished = true
					s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
						"trace_id":    traceID,
						"lane":        chosen.laneName,
						"model":       chosen.model,
						"attempt":     0,
						"source_kind": "text_tool_call",
						"reason":      "malformed tool call observed after user bytes flushed",
						"outcome":     "skipped_emitted_output",
					})
				}
				if attempt == 1 && retryEnabled && (malformed != nil || slices.Contains(fsm.Repairs(), "malformed_tool_unretryable")) {
					reason := "malformed tool call on retry"
					if malformed != nil {
						reason = malformed.Reason
					}
					failRetryDouble(reason, attempt0SourceKind)
					return
				}
				if malformed != nil && retryEnabled {
					if attempt == 0 && fsm.FlushedUserBytes() == 0 && len(validCalls) == 0 {
						attempt0RawPrev = malformed.Raw
						attempt0SourceKind = malformed.SourceKind
						attempt0Reason = malformed.Reason
						closeActiveUpstream(true)
						retryBody, rbErr := dialect.BuildConstrainedRetryBody(chosenBody, &clone, egress, chosen.laneCfg.Driver, !isStructuredFailure)
						if rbErr != nil {
							failRetryDouble(rbErr.Error(), malformed.SourceKind)
							return
						}
						retryResp, retryLease, rErr := s.acquireAndPostRetry(ctx, nil, chosen, egress, egress, retryBody, false)
						if rErr != nil {
							if ctx.Err() != nil {
								yield(ir.StreamEvent{}, ctx.Err())
								return
							}
							failRetryDouble(rErr.Error(), malformed.SourceKind)
							return
						}
						upstreamResp = retryResp
						activeLease = retryLease
						finalStatusCode = retryResp.StatusCode
						continue
					}
					repairs = appendUniqueTag(repairs, "malformed_tool_unretryable")
					if !retrySkippedPublished {
						retrySkippedPublished = true
						s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
							"trace_id":    traceID,
							"lane":        chosen.laneName,
							"model":       chosen.model,
							"attempt":     0,
							"source_kind": malformed.SourceKind,
							"reason":      malformed.Reason,
							"outcome":     "skipped_emitted_output",
						})
					}
					if len(invalidStructuredRaw) > 0 {
						for _, rawInv := range invalidStructuredRaw {
							fsmEvents = append(fsmEvents, ir.StreamEvent{Type: ir.EventTextDelta, Text: rawInv})
						}
					} else if malformed.Raw != "" {
						fsmEvents = append(fsmEvents, ir.StreamEvent{Type: ir.EventTextDelta, Text: malformed.Raw})
					}
				}
				if attempt == 1 {
					repairs = appendUniqueTag(repairs, "malformed_tool_retry")
					rawPrev = attempt0RawPrev
					if repPrev == "" && len(validCalls) > 0 {
						b, _ := json.Marshal(validCalls[0])
						repPrev = string(b)
					}
					s.publish("proxy.tool.retry", traceID, sessionID, "", map[string]any{
						"trace_id":    traceID,
						"lane":        chosen.laneName,
						"model":       chosen.model,
						"attempt":     1,
						"source_kind": attempt0SourceKind,
						"reason":      attempt0Reason,
						"outcome":     "succeeded",
					})
				}

				emitNonStream := func(ev ir.StreamEvent) bool {
					switch ev.Type {
					case ir.EventThinkingDelta:
						thinkingBuf.WriteString(ev.Text)
						ev.Text = revMap.Restore(ev.Text)
					case ir.EventTextDelta:
						textBuf.WriteString(ev.Text)
						ev.Text = revMap.Restore(ev.Text)
					case ir.EventToolCall:
						if ev.ToolCall != nil {
							ev.ToolCall.Arguments = json.RawMessage(revMap.Restore(string(ev.ToolCall.Arguments)))
							toolCalls = append(toolCalls, *ev.ToolCall)
						}
					}
					if !yield(ev, nil) {
						stopped = true
						return false
					}
					return true
				}
				if res.Thinking != "" && !stopped {
					emitNonStream(ir.StreamEvent{Type: ir.EventThinkingDelta, Text: res.Thinking})
				}
				for _, ev := range fsmEvents {
					if stopped {
						break
					}
					if ev.Type == ir.EventToolCall {
						continue
					}
					if !emitNonStream(ev) {
						break
					}
				}
				for _, tc := range validCalls {
					if stopped {
						break
					}
					tcCopy := tc
					if !emitNonStream(ir.StreamEvent{Type: ir.EventToolCall, ToolCall: &tcCopy}) {
						break
					}
				}
				if !stopped {
					emitNonStream(ir.StreamEvent{Type: ir.EventUsage, Usage: &usage})
					emitNonStream(ir.StreamEvent{Type: ir.EventDone, FinishReason: "stop"})
				}
				break
			}
		}

		repJSON, _ := json.Marshal(repairs)
		if len(repairs) == 0 {
			repJSON = []byte("[]")
		}
		tcJSON, _ := json.Marshal(toolCalls)
		cass := &cassette.Cassette{
			Header: cassette.Header{
				IngressDialect: "ir",
				EgressDialect:  string(egress),
				Lane:           chosen.laneName,
				ModelServed:    chosen.model,
				PrefixHash:     clone.PrefixHash,
			},
			Request: cassette.RequestRecord{Type: "request", Body: scrubReqPreview},
			Chunks:  recordedChunks,
			RepairedOutput: cassette.RepairedOutput{
				Type:           "repaired_output",
				RepairsApplied: repairs,
				Thinking:       thinkingBuf.String(),
				Text:           textBuf.String(),
				ToolCalls:      tcJSON,
			},
		}
		tokPerSec := s.finalizeStreamMetrics(context.Background(), traceID, sessionID, chosen, &usage, started)
		s.persistTrace(store.ProxyTraceRecord{
			TraceID:        traceID,
			SessionID:      sessionID,
			CallerTag:      callerTag,
			Mode:           "proxy",
			IngressDialect: "ir",
			EgressDialect:  string(egress),
			Lane:           chosen.laneName,
			ModelRequested: clone.Model,
			ModelServed:    chosen.model,
			PrefixHash:     clone.PrefixHash,
			KVPrefixStatus: kvStatus,
			StatusCode:     int64(finalStatusCode),
			InputTokens:    usage.InputTokens,
			OutputTokens:   usage.OutputTokens,
			CachedTokens:   usage.CachedInputTokens,
			TTFTMS:         ttftMS,
			TokensPerSec:   tokPerSec,
			CostUSD:        usage.EstimatedCostUSD,
			RepairsJSON:    string(repJSON),
			RedactionCount: redactionCount,
			FallbackHops:   fallbackHops,
			CreatedAtNS:    started.UnixNano(),
		}, repairs, rawPrev, repPrev, string(scrubReqPreview), textBuf.String(), cass)
	}
}

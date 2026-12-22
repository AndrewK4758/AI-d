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

		var revMap *guard.ReversibleMap
		if s.cfg.Guardrails.ReversibleMemoryMap && s.cfg.Guardrails.SecretMode == "redact" {
			revMap = guard.NewReversibleMap()
		}

		// Serialize to inspect/scrub secrets before dispatch (fail-closed).
		rawIR, err := json.Marshal(&clone)
		if err != nil {
			yield(ir.StreamEvent{}, fmt.Errorf("marshal ir request: %w", err))
			return
		}
		safeStr, hits, blocked, err := s.scanner.ScanAndTransform(string(rawIR), revMap)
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
		scrubReqPreview, _, err := s.scanner.ScrubBytes([]byte(safeStr))
		if err != nil {
			yield(ir.StreamEvent{}, fmt.Errorf("scrub request preview: %w", err))
			return
		}

		candidates := s.resolveCandidates(clone.Model)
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
		defer upstreamResp.Body.Close()
		defer func() {
			if activeLease != nil {
				activeLease.Release(upstreamResp.StatusCode < 500)
			}
		}()

		if upstreamResp.StatusCode >= 400 {
			b, _ := io.ReadAll(io.LimitReader(upstreamResp.Body, 4096))
			yield(ir.StreamEvent{}, fmt.Errorf("upstream status %d: %s", upstreamResp.StatusCode, strings.TrimSpace(string(b))))
			return
		}

		fsm := repair.NewFSM(repair.Options{
			MaxRepairBufferBytes: s.cfg.Guardrails.MaxRepairBufferBytes,
			TagLookaheadBytes:    s.cfg.Guardrails.TagLookaheadBytes,
			DeclaredTools:        clone.Tools,
		})

		var thinkingBuf, textBuf strings.Builder
		var toolCalls []ir.ToolCall
		var recordedChunks []cassette.SSEChunk
		var usage ir.UsageMetrics
		var ttftMS float64
		stopped := false

		emit := func(ev ir.StreamEvent) bool {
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
					ev.ToolCall.Arguments = json.RawMessage(revMap.Restore(string(ev.ToolCall.Arguments)))
					toolCalls = append(toolCalls, *ev.ToolCall)
				}
			case ir.EventUsage:
				if ev.Usage != nil {
					usage = *ev.Usage
				}
			}
			if !yield(ev, nil) {
				stopped = true
				return false
			}
			return true
		}

		isSSE := strings.Contains(upstreamResp.Header.Get("Content-Type"), "text/event-stream")
		if clone.Stream && isSSE {
			scanner := bufio.NewScanner(upstreamResp.Body)
			scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
			oaiParser := dialect.NewOpenAIStreamParser()
			var eventName string
			var seq int
			lastAt := started
			for scanner.Scan() && !stopped {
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

				var evs []ir.StreamEvent
				switch egress {
				case ir.DialectAnthropic:
					evs, _ = dialect.ParseAnthropicSSEEvent(eventName, data)
				case ir.DialectGemini:
					evs, _ = dialect.ParseGeminiSSEData(data)
				default:
					evs, _ = oaiParser.Feed(data)
				}
				for _, ev := range evs {
					if ev.Type == ir.EventTextDelta {
						for _, pe := range fsm.Feed(ev.Text) {
							if !emit(pe) {
								break
							}
						}
					} else if ev.Type == ir.EventDone {
						for _, pe := range fsm.Flush() {
							if !emit(pe) {
								break
							}
						}
						emit(ev)
					} else {
						emit(ev)
					}
					if stopped {
						break
					}
				}
				eventName = ""
			}
			if ctx.Err() != nil {
				yield(ir.StreamEvent{}, ctx.Err())
				return
			}
			if !stopped {
				for _, ev := range oaiParser.Flush() {
					if ev.Type == ir.EventDone {
						for _, pe := range fsm.Flush() {
							if !emit(pe) {
								break
							}
						}
					}
					if !stopped {
						emit(ev)
					}
					if stopped {
						break
					}
				}
			}
			if !stopped {
				for _, pe := range fsm.Flush() {
					if !emit(pe) {
						break
					}
				}
			}
		} else {
			rawResp, _ := io.ReadAll(io.LimitReader(upstreamResp.Body, 16<<20))
			if ctx.Err() != nil {
				yield(ir.StreamEvent{}, ctx.Err())
				return
			}
			recordedChunks = append(recordedChunks, cassette.SSEChunk{
				Type:    "sse_chunk",
				Seq:     0,
				DeltaMS: time.Since(started).Milliseconds(),
				Raw:     string(rawResp),
			})
			ttftMS = float64(time.Since(started).Microseconds()) / 1000.0
			res := extractNonStreamResponse(rawResp, egress)
			usage = res.Usage
			if res.Thinking != "" && !stopped {
				emit(ir.StreamEvent{Type: ir.EventThinkingDelta, Text: res.Thinking})
			}
			for _, ev := range append(fsm.Feed(res.Text), fsm.Flush()...) {
				if stopped {
					break
				}
				if !emit(ev) {
					break
				}
			}
			for _, tc := range res.ToolCalls {
				if stopped {
					break
				}
				tcCopy := tc
				if !emit(ir.StreamEvent{Type: ir.EventToolCall, ToolCall: &tcCopy}) {
					break
				}
			}
			if !stopped {
				emit(ir.StreamEvent{Type: ir.EventUsage, Usage: &usage})
				emit(ir.StreamEvent{Type: ir.EventDone, FinishReason: "stop"})
			}
		}

		repairs := fsm.Repairs()
		repJSON, _ := json.Marshal(repairs)
		if len(repairs) == 0 {
			repJSON = []byte("[]")
		}
		var rawPrev, repPrev string
		if p := fsm.Previews(); len(p) > 0 {
			rawPrev = p[0].Raw
			repPrev = p[0].Repaired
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
		elapsedSec := time.Since(started).Seconds()
		tokPerSec := 0.0
		if usage.OutputTokens > 0 && elapsedSec > 0 {
			tokPerSec = float64(usage.OutputTokens) / elapsedSec
		}
		usage.EstimatedCostUSD = EstimateCostUSD(chosen.laneCfg.Driver, chosen.model, usage.InputTokens, usage.OutputTokens, usage.CachedInputTokens)
		s.recordBudget(context.Background(), traceID, sessionID, usage.InputTokens+usage.OutputTokens, usage.EstimatedCostUSD)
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
			StatusCode:     int64(upstreamResp.StatusCode),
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

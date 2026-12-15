package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"google.golang.org/genai"

	"pi-go/internal/limits"
)

// StreamFunc matches (*genai.Models).GenerateContentStream directly.
// In production it is client.Models.GenerateContentStream; in tests it is a plain closure.
type StreamFunc func(ctx context.Context, model string, contents []*genai.Content, cfg *genai.GenerateContentConfig) iter.Seq2[*genai.GenerateContentResponse, error]

// NewStreamFunc creates an official google.golang.org/genai client and returns its streaming method.
func NewStreamFunc(ctx context.Context, apiKey, baseURL string) (StreamFunc, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, errors.New("gemini api key is required (set GEMINI_API_KEY or GOOGLE_API_KEY)")
	}
	cfg := &genai.ClientConfig{
		APIKey:  key,
		Backend: genai.BackendGeminiAPI,
	}
	if b := strings.TrimRight(strings.TrimSpace(baseURL), "/"); b != "" {
		// Split optional trailing /v1 or /v1beta into APIVersion so genai doesn't double it.
		switch {
		case strings.HasSuffix(b, "/v1beta"):
			cfg.HTTPOptions = genai.HTTPOptions{BaseURL: strings.TrimSuffix(b, "/v1beta") + "/", APIVersion: "v1beta"}
		case strings.HasSuffix(b, "/v1"):
			cfg.HTTPOptions = genai.HTTPOptions{BaseURL: strings.TrimSuffix(b, "/v1") + "/", APIVersion: "v1"}
		default:
			cfg.HTTPOptions = genai.HTTPOptions{BaseURL: b + "/"}
		}
	}
	client, err := genai.NewClient(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return client.Models.GenerateContentStream, nil
}

// Usage summarizes token counts from Gemini's usageMetadata.
type Usage struct {
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	ThoughtTokens int `json:"thought_tokens,omitempty"`
	CachedTokens  int `json:"cached_tokens,omitempty"`
	TotalTokens   int `json:"total_tokens"`
}

// ContextTokens returns the retained post-turn context size (prompt + visible output).
// Gemini's ThoughtsTokenCount is billed as output but not retained in subsequent turns' prompts.
func (u Usage) ContextTokens() int {
	if retained := u.InputTokens + u.OutputTokens; retained > 0 {
		return retained
	}
	if u.TotalTokens > 0 {
		if u.TotalTokens > u.ThoughtTokens {
			return u.TotalTokens - u.ThoughtTokens
		}
		return u.TotalTokens
	}
	return 0
}

func (u *Usage) Add(other Usage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.ThoughtTokens += other.ThoughtTokens
	u.CachedTokens += other.CachedTokens
	u.TotalTokens += other.TotalTokens
}

// TurnResult holds the assembled native genai.Content and metadata from one streamed model turn.
type TurnResult struct {
	Content    *genai.Content
	Usage      *Usage
	StopReason string
}

// StreamCallbacks receives live incremental text, thought, and usage updates during Collect.
type StreamCallbacks struct {
	OnText    func(delta string)
	OnThought func(delta string)
	OnUsage   func(usage Usage)
}

var (
	collectMaxRetries = 3
	collectBaseDelay  = 500 * time.Millisecond
	collectSleep      = sleepWithContext
)

// Collect consumes a Gemini GenerateContentStream, emits live deltas, and assembles a single
// native *genai.Content with all parts and ThoughtSignatures preserved verbatim.
// Transient API errors (429/502/503/504) before any delta is emitted are retried with jittered backoff.
func Collect(
	ctx context.Context,
	stream StreamFunc,
	model string,
	contents []*genai.Content,
	cfg *genai.GenerateContentConfig,
	cb StreamCallbacks,
) (TurnResult, error) {
	for attempt := 0; ; attempt++ {
		res, emitted, err := collectOnce(ctx, stream, model, contents, cfg, cb)
		if err == nil || emitted || ctx.Err() != nil || attempt >= collectMaxRetries || !isTransientAPIError(err) {
			return res, err
		}
		if serr := collectSleep(ctx, jitteredBackoff(collectBaseDelay, attempt)); serr != nil {
			res.StopReason = "aborted"
			return res, serr
		}
	}
}

var providerSlots = make(limits.Pool, limits.Setting("PI_PROVIDER_SLOTS", 8, 16))

const streamIdleTimeout = 3 * time.Minute

func collectOnce(
	ctx context.Context,
	stream StreamFunc,
	model string,
	contents []*genai.Content,
	cfg *genai.GenerateContentConfig,
	cb StreamCallbacks,
) (TurnResult, bool, error) {
	res := TurnResult{
		Content: &genai.Content{Role: genai.RoleModel},
	}

	var (
		activePart *genai.Part
		activeBuf  strings.Builder
		emitted    bool
	)
	flushPart := func() {
		if activePart != nil {
			activePart.Text = activeBuf.String()
			activeBuf.Reset()
			activePart = nil
		}
	}
	defer flushPart()

	appendTextLike := func(thought bool, text string, sig []byte) {
		if text == "" && len(sig) == 0 {
			return
		}
		emitted = true
		if activePart != nil && activePart.Thought == thought && len(activePart.ThoughtSignature) == 0 {
			activeBuf.WriteString(text)
			if len(sig) > 0 {
				activePart.ThoughtSignature = append([]byte(nil), sig...)
				flushPart()
			}
			return
		}
		flushPart()
		p := &genai.Part{Thought: thought}
		res.Content.Parts = append(res.Content.Parts, p)
		activePart = p
		activeBuf.WriteString(text)
		if len(sig) > 0 {
			p.ThoughtSignature = append([]byte(nil), sig...)
			flushPart()
		}
	}

	if stream == nil {
		return res, false, errors.New("missing provider")
	}
	if err := providerSlots.Acquire(ctx); err != nil {
		return res, false, err
	}
	defer providerSlots.Release()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(streamIdleTimeout, func() { cancel(errors.New("model stream idle for 3 minutes")) })
	defer timer.Stop()

	for chunk, err := range stream(ctx, model, contents, cfg) {
		timer.Reset(streamIdleTimeout)
		if err != nil {
			if ctx.Err() != nil {
				res.StopReason = "aborted"
				return res, emitted, context.Cause(ctx)
			}
			res.StopReason = "error"
			return res, emitted, err
		}
		if chunk == nil {
			continue
		}

		if chunk.UsageMetadata != nil {
			u := Usage{
				InputTokens:   int(chunk.UsageMetadata.PromptTokenCount),
				OutputTokens:  int(chunk.UsageMetadata.CandidatesTokenCount),
				ThoughtTokens: int(chunk.UsageMetadata.ThoughtsTokenCount),
				CachedTokens:  int(chunk.UsageMetadata.CachedContentTokenCount),
				TotalTokens:   int(chunk.UsageMetadata.TotalTokenCount),
			}
			res.Usage = &u
			if cb.OnUsage != nil {
				cb.OnUsage(u)
			}
		}

		if len(chunk.Candidates) == 0 {
			continue
		}
		cand := chunk.Candidates[0]
		if cand == nil {
			continue
		}
		if cand.FinishReason != "" && cand.FinishReason != genai.FinishReasonUnspecified {
			res.StopReason = normalizeFinishReason(cand.FinishReason)
		}
		if cand.Content == nil {
			continue
		}

		for _, p := range cand.Content.Parts {
			if p == nil {
				continue
			}
			if p.FunctionCall != nil {
				flushPart()
				emitted = true
				partCopy := &genai.Part{FunctionCall: cloneFunctionCall(p.FunctionCall)}
				if len(p.ThoughtSignature) > 0 {
					partCopy.ThoughtSignature = append([]byte(nil), p.ThoughtSignature...)
				}
				res.Content.Parts = append(res.Content.Parts, partCopy)
				continue
			}
			if p.Thought {
				appendTextLike(true, p.Text, p.ThoughtSignature)
				if p.Text != "" && cb.OnThought != nil {
					cb.OnThought(p.Text)
				}
				continue
			}
			if p.Text != "" || len(p.ThoughtSignature) > 0 {
				appendTextLike(false, p.Text, p.ThoughtSignature)
				if p.Text != "" && cb.OnText != nil {
					cb.OnText(p.Text)
				}
			}
		}
	}

	if ctx.Err() != nil {
		res.StopReason = "aborted"
		return res, emitted, context.Cause(ctx)
	}
	if !emitted {
		return res, false, fmt.Errorf("model returned no output (finish reason %q)", res.StopReason)
	}
	// EOF alone does not establish that the provider finished generating the
	// turn. Returning an error lets the agent preserve text but discard calls.
	switch res.StopReason {
	case "stop":
		for _, call := range ContentFunctionCalls(res.Content) {
			if (call.WillContinue != nil && *call.WillContinue) || len(call.PartialArgs) != 0 {
				res.StopReason = "error"
				return res, emitted, errors.New("model returned an incomplete tool call")
			}
		}
	case "length":
		// Keep the existing truncation badge for text-only answers.
		if len(ContentFunctionCalls(res.Content)) != 0 {
			return res, emitted, errors.New("model hit the token limit during a tool turn; no calls executed")
		}
	case "":
		res.StopReason = "error"
		return res, emitted, errors.New("model stream ended without a finish reason")
	default:
		return res, emitted, fmt.Errorf("model stopped unexpectedly (finish reason %q)", res.StopReason)
	}
	return res, emitted, nil
}

func isTransientAPIError(err error) bool {
	apiErr, ok := asAPIError(err)
	if !ok {
		return false
	}
	switch apiErr.Code {
	case http.StatusTooManyRequests,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	case 0:
		return apiErr.Status == "UNAVAILABLE" || apiErr.Status == "RESOURCE_EXHAUSTED"
	default:
		return false
	}
}

func jitteredBackoff(base time.Duration, attempt int) time.Duration {
	delay := base << attempt
	if delay > 10*time.Second {
		delay = 10 * time.Second
	}
	// Apply 50%..100% jitter to avoid synchronized retry storms.
	half := delay / 2
	if half <= 0 {
		return delay
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func normalizeFinishReason(r genai.FinishReason) string {
	switch r {
	case genai.FinishReasonStop:
		return "stop"
	case genai.FinishReasonMaxTokens:
		return "length"
	default:
		return strings.ToLower(string(r))
	}
}

// --- Native *genai.Content helpers ---

// UserContent builds a plain-text user turn.
func UserContent(text string) *genai.Content {
	return genai.NewContentFromText(text, genai.RoleUser)
}

// ContentText concatenates all visible (non-thought) text parts.
func ContentText(c *genai.Content) string {
	if c == nil {
		return ""
	}
	var sb strings.Builder
	for _, p := range c.Parts {
		if p != nil && !p.Thought && p.Text != "" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// ContentThoughts concatenates all thought parts.
func ContentThoughts(c *genai.Content) string {
	if c == nil {
		return ""
	}
	var sb strings.Builder
	for _, p := range c.Parts {
		if p != nil && p.Thought && p.Text != "" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// ContentFunctionCalls returns all FunctionCall parts in c.
func ContentFunctionCalls(c *genai.Content) []*genai.FunctionCall {
	if c == nil {
		return nil
	}
	var calls []*genai.FunctionCall
	for _, p := range c.Parts {
		if p != nil && p.FunctionCall != nil {
			calls = append(calls, p.FunctionCall)
		}
	}
	return calls
}

// ContentFunctionResponses returns all FunctionResponse parts in c.
func ContentFunctionResponses(c *genai.Content) []*genai.FunctionResponse {
	if c == nil {
		return nil
	}
	var out []*genai.FunctionResponse
	for _, p := range c.Parts {
		if p != nil && p.FunctionResponse != nil {
			out = append(out, p.FunctionResponse)
		}
	}
	return out
}

// IsFunctionResponseContent reports whether c carries tool responses.
func IsFunctionResponseContent(c *genai.Content) bool {
	return len(ContentFunctionResponses(c)) > 0
}

// NewFunctionResponsePart builds a FunctionResponse part using the standard {"output"} or {"error"} payload.
func NewFunctionResponsePart(call *genai.FunctionCall, output string, err error) *genai.Part {
	payload := map[string]any{"output": output}
	if err != nil {
		errMsg := output
		if errMsg == "" {
			errMsg = err.Error()
		}
		payload = map[string]any{"error": errMsg}
	}
	return &genai.Part{
		FunctionResponse: &genai.FunctionResponse{
			ID:       call.ID,
			Name:     call.Name,
			Response: payload,
		},
	}
}

// FunctionResponseText extracts display text and error status from a FunctionResponse payload.
func FunctionResponseText(fr *genai.FunctionResponse) (text string, isError bool) {
	if fr == nil || fr.Response == nil {
		return "", false
	}
	if s, ok := fr.Response["output"].(string); ok {
		return s, false
	}
	if s, ok := fr.Response["error"].(string); ok {
		return s, true
	}
	if b, err := json.Marshal(fr.Response); err == nil {
		return string(b), false
	}
	return "", false
}

// StripFunctionCalls returns a copy of c with FunctionCall parts removed, or nil if no parts remain.
// Used when persisting partial aborted streams so history never contains unanswered tool calls.
func StripFunctionCalls(c *genai.Content) *genai.Content {
	if c == nil || len(c.Parts) == 0 {
		return nil
	}
	kept := make([]*genai.Part, 0, len(c.Parts))
	for _, p := range c.Parts {
		if p != nil && p.FunctionCall == nil {
			kept = append(kept, ClonePart(p))
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return &genai.Content{Role: c.Role, Parts: kept}
}

// CloneContent returns a deep copy of c safe to mutate independently.
func CloneContent(c *genai.Content) *genai.Content {
	return cloneContent(c, true)
}

// CloneContentSharedMedia clones c with mutable fields copied while sharing immutable InlineData.Data
// slices read-only, avoiding multi-MB byte copies on append/API prep.
func CloneContentSharedMedia(c *genai.Content) *genai.Content {
	return cloneContent(c, false)
}

func cloneContent(c *genai.Content, copyMedia bool) *genai.Content {
	if c == nil {
		return nil
	}
	out := &genai.Content{Role: c.Role}
	if len(c.Parts) > 0 {
		out.Parts = make([]*genai.Part, len(c.Parts))
		for i, p := range c.Parts {
			out.Parts[i] = clonePart(p, copyMedia)
		}
	}
	return out
}

// ClonePart returns a deep copy of p safe to mutate independently.
func ClonePart(p *genai.Part) *genai.Part {
	return clonePart(p, true)
}

func clonePart(p *genai.Part, copyMedia bool) *genai.Part {
	if p == nil {
		return nil
	}
	cp := *p
	if len(p.ThoughtSignature) > 0 {
		cp.ThoughtSignature = append([]byte(nil), p.ThoughtSignature...)
	}
	if p.FunctionCall != nil {
		cp.FunctionCall = cloneFunctionCall(p.FunctionCall)
	}
	if p.FunctionResponse != nil {
		cp.FunctionResponse = cloneFunctionResponse(p.FunctionResponse)
	}
	if p.InlineData != nil {
		blob := *p.InlineData
		if copyMedia && len(blob.Data) > 0 {
			blob.Data = append([]byte(nil), blob.Data...)
		}
		cp.InlineData = &blob
	}
	if p.FileData != nil {
		fd := *p.FileData
		cp.FileData = &fd
	}
	if p.ExecutableCode != nil {
		ec := *p.ExecutableCode
		cp.ExecutableCode = &ec
	}
	if p.CodeExecutionResult != nil {
		cer := *p.CodeExecutionResult
		cp.CodeExecutionResult = &cer
	}
	if p.PartMetadata != nil {
		cp.PartMetadata = cloneMap(p.PartMetadata)
	}
	return &cp
}

func cloneFunctionCall(fc *genai.FunctionCall) *genai.FunctionCall {
	if fc == nil {
		return nil
	}
	cp := *fc
	if fc.Args != nil {
		cp.Args = cloneMap(fc.Args)
	}
	if fc.WillContinue != nil {
		b := *fc.WillContinue
		cp.WillContinue = &b
	}
	if len(fc.PartialArgs) > 0 {
		cp.PartialArgs = make([]*genai.PartialArg, len(fc.PartialArgs))
		for i, pa := range fc.PartialArgs {
			if pa != nil {
				paCopy := *pa
				cp.PartialArgs[i] = &paCopy
			}
		}
	}
	return &cp
}

func cloneFunctionResponse(fr *genai.FunctionResponse) *genai.FunctionResponse {
	if fr == nil {
		return nil
	}
	cp := *fr
	if fr.Response != nil {
		cp.Response = cloneMap(fr.Response)
	}
	if fr.WillContinue != nil {
		b := *fr.WillContinue
		cp.WillContinue = &b
	}
	if len(fr.Parts) > 0 {
		cp.Parts = make([]*genai.FunctionResponsePart, len(fr.Parts))
		for i, rp := range fr.Parts {
			if rp != nil {
				rpCopy := *rp
				if rp.InlineData != nil {
					blob := *rp.InlineData
					if len(blob.Data) > 0 {
						blob.Data = append([]byte(nil), blob.Data...)
					}
					rpCopy.InlineData = &blob
				}
				if rp.FileData != nil {
					fd := *rp.FileData
					rpCopy.FileData = &fd
				}
				cp.Parts[i] = &rpCopy
			}
		}
	}
	return &cp
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneAny(v)
	}
	return out
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []any:
		cp := make([]any, len(x))
		for i, elem := range x {
			cp[i] = cloneAny(elem)
		}
		return cp
	case []string:
		return append([]string(nil), x...)
	case []byte:
		return append([]byte(nil), x...)
	default:
		return v
	}
}

// PrepareContentsForAPI merges adjacent same-role turns (e.g. !bash + user prompt),
// drops unsigned display-only thought summaries while preserving every ThoughtSignature,
// and synthesizes "interrupted" FunctionResponses for any unanswered FunctionCalls.
// InlineData.Data byte slices are treated as immutable and shared read-only to avoid
// repeatedly copying multi-MB image buffers across multi-turn tool loops.
func PrepareContentsForAPI(in []*genai.Content) []*genai.Content {
	var out []*genai.Content
	for _, c := range in {
		if c == nil || len(c.Parts) == 0 {
			continue
		}
		var kept []*genai.Part
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			// Drop display-only thought text unless it carries a ThoughtSignature.
			if p.Thought && len(p.ThoughtSignature) == 0 && p.FunctionCall == nil {
				continue
			}
			kept = append(kept, clonePart(p, false))
		}
		if len(kept) == 0 {
			continue
		}
		role := c.Role
		if role == "" {
			role = genai.RoleUser
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Parts = append(out[n-1].Parts, kept...)
			continue
		}
		partsCopy := make([]*genai.Part, len(kept))
		copy(partsCopy, kept)
		out = append(out, &genai.Content{Role: role, Parts: partsCopy})
	}
	return repairUnansweredCalls(out)
}

func repairUnansweredCalls(contents []*genai.Content) []*genai.Content {
	out := make([]*genai.Content, 0, len(contents))
	for i := 0; i < len(contents); i++ {
		cur := contents[i]
		out = append(out, cur)
		if cur.Role != genai.RoleModel {
			continue
		}
		calls := ContentFunctionCalls(cur)
		if len(calls) == 0 {
			continue
		}

		var nextUser *genai.Content
		if i+1 < len(contents) && contents[i+1].Role == genai.RoleUser {
			nextUser = contents[i+1]
		}

		answeredByID := make(map[string]int)
		answeredByName := make(map[string]int)
		if nextUser != nil {
			for _, fr := range ContentFunctionResponses(nextUser) {
				if fr.ID != "" {
					answeredByID[fr.ID]++
				} else {
					answeredByName[fr.Name]++
				}
			}
		}

		var missing []*genai.Part
		for _, call := range calls {
			if call.ID != "" && answeredByID[call.ID] > 0 {
				answeredByID[call.ID]--
				continue
			}
			if answeredByName[call.Name] > 0 {
				answeredByName[call.Name]--
				continue
			}
			missing = append(missing, NewFunctionResponsePart(call, "", errors.New("interrupted")))
		}
		if len(missing) == 0 {
			continue
		}

		if nextUser != nil {
			existing := nextUser.Parts
			insertAt := 0
			for insertAt < len(existing) && existing[insertAt] != nil && existing[insertAt].FunctionResponse != nil {
				insertAt++
			}
			merged := make([]*genai.Part, 0, len(existing)+len(missing))
			merged = append(merged, existing[:insertAt]...)
			merged = append(merged, missing...)
			merged = append(merged, existing[insertAt:]...)
			nextUser.Parts = merged
		} else {
			out = append(out, &genai.Content{
				Role:  genai.RoleUser,
				Parts: missing,
			})
		}
	}
	return out
}

// IsContextOverflow reports whether err indicates the prompt exceeded Gemini's context window.
// Structured genai.APIError codes/statuses are checked first so rate limits (429) or server errors
// are never misclassified as context overflows.
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	if apiErr, ok := asAPIError(err); ok {
		if apiErr.Code == http.StatusRequestEntityTooLarge {
			return true
		}
		if apiErr.Code != 0 && apiErr.Code != http.StatusBadRequest {
			return false
		}
		if apiErr.Status != "" && apiErr.Status != "INVALID_ARGUMENT" && apiErr.Status != "FAILED_PRECONDITION" {
			return false
		}
		if containsContextOverflowPhrase(apiErr.Message) {
			return true
		}
		for _, detail := range apiErr.Details {
			if b, merr := json.Marshal(detail); merr == nil && containsContextOverflowPhrase(string(b)) {
				return true
			}
		}
		return false
	}
	return containsContextOverflowPhrase(err.Error())
}

func asAPIError(err error) (genai.APIError, bool) {
	var apiErr genai.APIError
	if errors.As(err, &apiErr) {
		return apiErr, true
	}
	var apiErrPtr *genai.APIError
	if errors.As(err, &apiErrPtr) && apiErrPtr != nil {
		return *apiErrPtr, true
	}
	return genai.APIError{}, false
}

func containsContextOverflowPhrase(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "exceeds the maximum number of tokens") ||
		strings.Contains(lower, "token count exceeds") ||
		strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "request payload size exceeds") ||
		strings.Contains(lower, "context length exceeded")
}

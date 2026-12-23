package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// idleTimeout is how long the server may stay silent before pi gives up on it. Any
	// line resets it, including a ping.
	idleTimeout = 3 * time.Minute
	// maxLine bounds one response line. A done line repeats the whole answer.
	maxLine = 32 << 20
)

// Client is the HTTP implementation of Backend.
type Client struct {
	baseURL string
	http    *http.Client

	idle time.Duration
	// Used by Check. trace sees every raw line; checkEnd also verifies that the stream
	// closes right after its done or error line.
	trace    func(line []byte)
	checkEnd bool
}

var _ Backend = (*Client)(nil)

// NewClient returns a Client for a server at baseURL, such as http://127.0.0.1:9000.
func NewClient(baseURL string) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return &Client{
		baseURL: strings.TrimSuffix(baseURL, "/v1"),
		http:    &http.Client{},
		idle:    idleTimeout,
	}
}

// Models calls GET /v1/models.
func (c *Client) Models(ctx context.Context) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, "/v1/models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLine))
	if err != nil {
		return nil, fmt.Errorf("read model list: %w", err)
	}
	c.traceLine(raw)
	return decodeModels(raw)
}

// Turn calls POST /v1/turn and reads the stream up to its done or error line.
// It returns *Error for a failure the server reported and *ContractError for a response
// that does not follow the contract.
func (c *Client) Turn(ctx context.Context, req TurnRequest, onDelta func(Delta)) (TurnResult, error) {
	if req.Messages == nil {
		req.Messages = []Message{}
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return TurnResult{}, fmt.Errorf("encode turn request: %w", err)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(c.idle, func() { cancel(fmt.Errorf("model server sent nothing for %s", c.idle)) })
	defer timer.Stop()

	resp, err := c.do(ctx, http.MethodPost, "/v1/turn", &body)
	if err != nil {
		return TurnResult{}, err
	}
	defer resp.Body.Close()

	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(make([]byte, 0, 64<<10), maxLine)
	for n := 1; lines.Scan(); n++ {
		timer.Reset(c.idle)
		line := bytes.TrimSpace(lines.Bytes())
		if len(line) == 0 {
			continue
		}
		c.traceLine(line)
		res, final, err := readLine(line, n, req, onDelta)
		var broken *ContractError
		if final && c.checkEnd && !errors.As(err, &broken) {
			if endErr := c.expectEnd(lines, cancel); endErr != nil {
				return TurnResult{}, endErr
			}
		}
		if final || err != nil {
			return res, err
		}
	}
	if ctx.Err() != nil {
		return TurnResult{}, context.Cause(ctx)
	}
	if err := lines.Err(); errors.Is(err, bufio.ErrTooLong) {
		return TurnResult{}, contractErrorf("a line is longer than %d MiB", maxLine>>20)
	} else if err != nil {
		return TurnResult{}, fmt.Errorf("model server connection dropped before the turn finished: %w", err)
	}
	return TurnResult{}, contractErrorf("the stream ended without a done or error line")
}

// readLine handles one line. final reports whether it was the done or error line.
func readLine(line []byte, n int, req TurnRequest, onDelta func(Delta)) (res TurnResult, final bool, err error) {
	var probs problems
	where := fmt.Sprintf("line %d", n)
	if !json.Valid(line) {
		return res, false, contractErrorf("%s is not valid JSON: %.80q", where, line)
	}
	o, ok := readObject(line, where, &probs)
	if !ok {
		return res, false, probs.err()
	}
	switch kind := o.id("type"); kind {
	case PartText, PartThought:
		if text := o.str("delta", true); text != "" && onDelta != nil {
			onDelta(Delta{Type: kind, Text: text})
		}
	case "done":
		o.path = ""
		res, err = decodeDone(o, req)
		return res, true, err
	case "error":
		e := decodeError(o)
		if err := probs.err(); err != nil {
			return res, true, err
		}
		return res, true, e
	}
	// Unknown line types are ignored so the server can add its own.
	return res, false, probs.err()
}

func decodeError(o object) *Error {
	return &Error{Code: o.id("code"), Message: o.id("message")}
}

func (c *Client) expectEnd(lines *bufio.Scanner, cancel context.CancelCauseFunc) error {
	const grace = 5 * time.Second
	open := time.AfterFunc(grace, func() { cancel(errors.New("stream left open")) })
	for lines.Scan() {
		if line := bytes.TrimSpace(lines.Bytes()); len(line) > 0 {
			open.Stop()
			c.traceLine(line)
			return contractErrorf("nothing may follow the done or error line, got %.80q", line)
		}
	}
	if !open.Stop() {
		return contractErrorf("the response must end after the done or error line, but it was still open %s later", grace)
	}
	return nil
}

func (c *Client) traceLine(line []byte) {
	if c.trace != nil {
		c.trace(line)
	}
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("model server address: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		return nil, fmt.Errorf("cannot reach the model server: %w", err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	c.traceLine(raw)
	var probs problems
	if o, ok := readObject(raw, "error", &probs); ok && o.str("type", true) == "error" {
		if e := decodeError(o); len(probs) == 0 {
			return nil, e
		}
	}
	return nil, contractErrorf("%s %s returned HTTP %d without a valid error object: %.200q", method, path, resp.StatusCode, raw)
}

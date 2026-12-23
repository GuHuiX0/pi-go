# Model server contract

This is the structure your local server has to return so pi can use it. What happens inside the server is up to you: take whatever your model produces, convert it to this shape and send it.

The server has two endpoints:

| Endpoint | Purpose |
|---|---|
| `POST /v1/turn` | Run the model once and return one complete answer |
| `GET /v1/models` | List the models pi can choose |

Check your server at any time with:

```sh
go run ./cmd/pi-check -url http://127.0.0.1:9000
```

## What you must return

The response to `/v1/turn` is HTTP 200 with one JSON object per line. Every object has a `type`. The smallest valid response is a single `done` line:

```jsonl
{"type":"done","stop_reason":"stop","message":{"role":"assistant","parts":[{"type":"text","text":"Hello"}]},"usage":{"input_tokens":812,"output_tokens":24}}
```

When the model wants a tool, the `done` line contains a `tool_call` part:

```jsonl
{"type":"done","stop_reason":"tool_calls","message":{"role":"assistant","parts":[{"type":"text","text":"Let me check."},{"type":"tool_call","id":"c1","name":"read","args":{"path":"main.go"}}]},"usage":{"input_tokens":812,"output_tokens":24}}
```

### Fields of `done`

| Field | Type | Required | Meaning |
|---|---|---|---|
| `type` | string | yes | `"done"` |
| `stop_reason` | string | yes | See below |
| `message.role` | string | yes | `"assistant"` |
| `message.parts` | array | yes | At least one part, in the order the model produced them |
| `message.state` | any JSON | no | Anything you want back next turn. pi stores it and never reads it |
| `usage.input_tokens` | integer | yes | All prompt tokens, including cached ones |
| `usage.output_tokens` | integer | yes | Answer and tool call tokens, not counting thinking |
| `usage.thought_tokens` | integer | no | Thinking tokens |
| `usage.cached_tokens` | integer | no | The part of `input_tokens` that came from a cache |

`usage` matters because pi uses it to decide when to compact the history. If your model doesn't report tokens, send an estimate, not 0.

### `stop_reason`

| Value | When | Tool calls in `parts` |
|---|---|---|
| `"stop"` | The model finished its answer | None |
| `"tool_calls"` | The model wants tools run | At least one |
| `"length"` | The answer was cut off by a token limit | None. Drop unfinished calls |

### Parts you can return

| `type` | Other fields | Notes |
|---|---|---|
| `"text"` | `text`: string | The visible answer |
| `"thought"` | `text`: string | Thinking to show and save. Optional |
| `"tool_call"` | `id`: string, `name`: string, `args`: object | See below |

For each tool call:

- `id` is not empty and never repeats within a conversation. If your model doesn't produce IDs, generate them.
- `name` is one of the tools in the request.
- `args` is a JSON object, not a string containing JSON. It has to match that tool's `parameters` schema.

If the model's output doesn't fit, repair it, ask the model again or return an error. pi rejects the whole turn when any of this is wrong.

### When something fails

End the stream with an `error` line in place of `done`:

```jsonl
{"type":"error","code":"context_overflow","message":"The prompt is 9000 tokens over the limit"}
```

`code` and `message` are both required. pi reacts to one code, `context_overflow`, by compacting the history and trying again. Use any other code you like, such as `rate_limited` or `model_error`; pi shows the message to the user. Do your own retries before you send an error.

If you fail before the stream starts, you can return the same object with an HTTP 4xx or 5xx status. A request with an empty `messages` array must get an error.

## Optional: live output

Send these before `done` to show progress while the model works:

```jsonl
{"type":"thought","delta":"I should open it"}
{"type":"text","delta":"Let me "}
{"type":"text","delta":"check."}
{"type":"ping"}
{"type":"done","stop_reason":"stop","message":{"role":"assistant","parts":[{"type":"text","text":"Let me check."}]},"usage":{"input_tokens":812,"output_tokens":24}}
```

- `text` and `thought` lines are for display only. `done` still has to contain the full answer.
- `ping` means "still working". pi gives up after 3 minutes without a line, so send one every 30 seconds or so when nothing else is going out.
- Flush after every line, or the output arrives all at once.

## What pi sends you

The body of `POST /v1/turn`:

```json
{
  "model": "my-model",
  "thinking": "medium",
  "system": "You are a coding agent...",
  "tools": [
    {
      "name": "read",
      "description": "Read a file",
      "parameters": {
        "type": "object",
        "properties": {"path": {"type": "string"}},
        "required": ["path"]
      }
    }
  ],
  "messages": [
    {"role": "user", "parts": [{"type": "text", "text": "What is in main.go?"}]},
    {"role": "assistant", "parts": [{"type": "tool_call", "id": "c1", "name": "read", "args": {"path": "main.go"}}], "state": "your-own-data"},
    {"role": "tool", "parts": [{"type": "tool_result", "id": "c1", "output": "package main...", "is_error": false}]}
  ]
}
```

- `thinking`, `system` and `tools` are left out when they don't apply.
- `parameters` is a [JSON Schema](https://json-schema.org/) object.
- `messages` is the full history every time, so your server doesn't have to remember conversations. Your own earlier messages come back as you sent them, including `thought` parts and `state`. Fields that aren't in this document are not sent back.
- A `tool` message answers every tool call in the assistant message before it. Match them by `id`.
- User messages can also contain `{"type": "image", "mime_type": "image/png", "data": "<base64>"}`.
- If pi closes the connection, the user pressed Stop. Stop generating.

## `GET /v1/models`

```json
{
  "models": [
    {"id": "my-model", "description": "My local model", "context_window": 128000, "thinking": ["off", "low", "medium", "high"]}
  ]
}
```

`id` and `context_window` are required. `thinking` lists the levels the model supports, out of `off`, `minimal`, `low`, `medium` and `high`. Leave it out if the model has none.

## General rules

- **Extra fields are fine.** pi ignores fields and line types it doesn't know. It doesn't ignore part types it doesn't know, because that could hide a tool call.
- **Missing, renamed or mistyped fields are errors.** Names are case sensitive, and `null` counts as missing.
- **One ending per response.** Send exactly one `done` or `error`, then end the response.
- **Keep it local.** Version 1 has no login, so listen on `127.0.0.1` only.
- **Changes.** New optional fields can be added at any time. Renaming or removing one means a new `/v2` path.

The same contract in Go is in `internal/backend/protocol.go`.

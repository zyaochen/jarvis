package runner

import (
	"encoding/json"
	"strings"
)

type parser func(line []byte, res *Result)

func parserFor(client string) parser {
	if client == "codex" {
		return parseCodex
	}
	return parseClaude // cursor-agent speaks the same stream-json result shape
}

type claudeEvent struct {
	Type       string          `json:"type"`
	Subtype    string          `json:"subtype"`
	IsError    bool            `json:"is_error"`
	Result     string          `json:"result"`
	SessionID  string          `json:"session_id"`
	CostUSD    float64         `json:"total_cost_usd"`
	Structured json.RawMessage `json:"structured_output"`
	Usage      struct {
		Input       int `json:"input_tokens"`
		CacheCreate int `json:"cache_creation_input_tokens"`
		CacheRead   int `json:"cache_read_input_tokens"`
		Output      int `json:"output_tokens"`
	} `json:"usage"`
	Model   string `json:"model"`
	Message struct {
		ID    string `json:"id"`
		Usage struct {
			Input       int `json:"input_tokens"`
			CacheCreate int `json:"cache_creation_input_tokens"`
			CacheRead   int `json:"cache_read_input_tokens"`
			Output      int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

func parseClaude(line []byte, res *Result) {
	var e claudeEvent
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch e.Type {
	case "system":
		if e.Subtype == "init" && e.Model != "" && res.Model == "" {
			res.Model = e.Model
		}
		if e.SessionID != "" {
			res.Session = e.SessionID
		}
	case "assistant":
		// Running totals, so a run that times out before its result event
		// still reports what it spent. One message arrives once per content
		// block with the same usage, hence the id check.
		if e.Message.ID == "" || res.seen[e.Message.ID] {
			return
		}
		if res.seen == nil {
			res.seen = map[string]bool{}
		}
		res.seen[e.Message.ID] = true
		u := e.Message.Usage
		res.TokensIn += u.Input + u.CacheCreate + u.CacheRead
		res.TokensOut += u.Output
		res.Partial = true
	case "result":
		res.Partial = false
		res.Text = e.Result
		res.Session = e.SessionID
		res.CostUSD = e.CostUSD
		res.TokensIn = e.Usage.Input + e.Usage.CacheCreate + e.Usage.CacheRead
		res.TokensOut = e.Usage.Output
		if len(e.Structured) > 0 && string(e.Structured) != "null" {
			res.Structured = e.Structured
		}
		if e.IsError || (e.Subtype != "" && e.Subtype != "success") {
			res.Error = strings.TrimSpace("claude result " + e.Subtype + ": " + firstLine(e.Result))
		}
	}
}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Item     struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Usage struct {
		Input     int `json:"input_tokens"`
		Output    int `json:"output_tokens"`
		Reasoning int `json:"reasoning_output_tokens"`
	} `json:"usage"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

func parseCodex(line []byte, res *Result) {
	var e codexEvent
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch e.Type {
	case "thread.started":
		res.Session = e.ThreadID
	case "item.completed":
		if e.Item.Type == "agent_message" {
			res.Text = e.Item.Text
			if json.Valid([]byte(strings.TrimSpace(e.Item.Text))) && strings.HasPrefix(strings.TrimSpace(e.Item.Text), "{") {
				res.Structured = json.RawMessage(strings.TrimSpace(e.Item.Text))
			}
		}
	case "turn.completed":
		res.TokensIn += e.Usage.Input
		res.TokensOut += e.Usage.Output + e.Usage.Reasoning
	case "turn.failed":
		res.Error = "codex turn failed: " + firstLine(e.Error.Message)
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

package llm

import (
	"strings"

	"google.golang.org/genai"
)

// ThinkingLevel controls Gemini's internal reasoning effort.
type ThinkingLevel string

const (
	ThinkingOff     ThinkingLevel = "off"
	ThinkingMinimal ThinkingLevel = "minimal"
	ThinkingLow     ThinkingLevel = "low"
	ThinkingMedium  ThinkingLevel = "medium"
	ThinkingHigh    ThinkingLevel = "high"
)

// ValidThinkingLevels lists all supported thinking levels in order.
var ValidThinkingLevels = []ThinkingLevel{
	ThinkingOff,
	ThinkingMinimal,
	ThinkingLow,
	ThinkingMedium,
	ThinkingHigh,
}

// ParseThinkingLevel parses a case-insensitive thinking level string.
func ParseThinkingLevel(s string) (ThinkingLevel, bool) {
	lvl := ThinkingLevel(strings.ToLower(strings.TrimSpace(s)))
	for _, valid := range ValidThinkingLevels {
		if lvl == valid {
			return lvl, true
		}
	}
	return "", false
}

// ThinkingStyle indicates whether a model uses thinkingBudget (2.5) or thinkingLevel (3.x).
type ThinkingStyle int

const (
	ThinkingStyleNone ThinkingStyle = iota
	ThinkingStyleBudget
	ThinkingStyleLevel
)

// ModelInfo describes a Gemini model's context window and thinking style.
type ModelInfo struct {
	ID            string
	Description   string
	ContextWindow int
	ThinkingStyle ThinkingStyle
	AllowDisable  bool
}

const DefaultModel = "gemini-2.5-pro"

// DefaultGeminiModels lists the curated Gemini models shown in /model.
var DefaultGeminiModels = []ModelInfo{
	{ID: "gemini-2.5-pro", Description: "Gemini 2.5 Pro — strong reasoning & coding", ContextWindow: 1_048_576, ThinkingStyle: ThinkingStyleBudget, AllowDisable: false},
	{ID: "gemini-2.5-flash", Description: "Gemini 2.5 Flash — fast & balanced", ContextWindow: 1_048_576, ThinkingStyle: ThinkingStyleBudget, AllowDisable: true},
	{ID: "gemini-2.5-flash-lite", Description: "Gemini 2.5 Flash-Lite — ultra fast & low cost", ContextWindow: 1_048_576, ThinkingStyle: ThinkingStyleBudget, AllowDisable: true},
	{ID: "gemini-3-pro-preview", Description: "Gemini 3 Pro Preview — next-gen reasoning", ContextWindow: 1_048_576, ThinkingStyle: ThinkingStyleLevel, AllowDisable: false},
	{ID: "gemini-3-flash-preview", Description: "Gemini 3 Flash Preview — next-gen fast reasoning", ContextWindow: 1_048_576, ThinkingStyle: ThinkingStyleLevel, AllowDisable: true},
	{ID: "gemini-3.1-pro-preview", Description: "Gemini 3.1 Pro Preview — latest flagship reasoning", ContextWindow: 1_048_576, ThinkingStyle: ThinkingStyleLevel, AllowDisable: false},
	{ID: "gemini-3.1-flash-lite-preview", Description: "Gemini 3.1 Flash-Lite Preview — latest fast lightweight", ContextWindow: 1_048_576, ThinkingStyle: ThinkingStyleLevel, AllowDisable: true},
}

// LookupModel returns metadata for modelID, inferring defaults for custom/newer Gemini IDs.
func LookupModel(modelID string) ModelInfo {
	id := strings.TrimPrefix(strings.TrimSpace(modelID), "models/")
	for _, m := range DefaultGeminiModels {
		if strings.EqualFold(m.ID, id) {
			return m
		}
	}
	lower := strings.ToLower(id)
	info := ModelInfo{
		ID:            id,
		Description:   "Custom Gemini model",
		ContextWindow: 1_048_576,
		ThinkingStyle: ThinkingStyleBudget,
		AllowDisable:  !strings.Contains(lower, "pro"),
	}
	switch {
	case strings.Contains(lower, "gemini-3") || strings.Contains(lower, "gemini-4"):
		info.ThinkingStyle = ThinkingStyleLevel
	case strings.Contains(lower, "gemini-2.0") || strings.Contains(lower, "gemini-1.5"):
		info.ThinkingStyle = ThinkingStyleNone
	}
	return info
}

// BuildThinkingConfig constructs a native genai.ThinkingConfig for modelID and level.
func BuildThinkingConfig(modelID string, level ThinkingLevel) *genai.ThinkingConfig {
	model := LookupModel(modelID)
	if level == "" || model.ThinkingStyle == ThinkingStyleNone {
		return nil
	}

	switch model.ThinkingStyle {
	case ThinkingStyleBudget:
		var budget int32
		switch level {
		case ThinkingOff:
			if !model.AllowDisable {
				return &genai.ThinkingConfig{IncludeThoughts: false}
			}
			budget = 0
			return &genai.ThinkingConfig{IncludeThoughts: false, ThinkingBudget: &budget}
		case ThinkingMinimal:
			budget = 1024
		case ThinkingLow:
			budget = 2048
		case ThinkingMedium:
			budget = 8192
		case ThinkingHigh:
			budget = 24576
		default:
			return nil
		}
		return &genai.ThinkingConfig{IncludeThoughts: true, ThinkingBudget: &budget}

	case ThinkingStyleLevel:
		switch level {
		case ThinkingOff:
			if model.AllowDisable {
				return &genai.ThinkingConfig{IncludeThoughts: false, ThinkingLevel: genai.ThinkingLevelMinimal}
			}
			return &genai.ThinkingConfig{IncludeThoughts: false}
		case ThinkingMinimal:
			if model.AllowDisable {
				return &genai.ThinkingConfig{IncludeThoughts: true, ThinkingLevel: genai.ThinkingLevelMinimal}
			}
			return &genai.ThinkingConfig{IncludeThoughts: true, ThinkingLevel: genai.ThinkingLevelLow}
		case ThinkingLow:
			return &genai.ThinkingConfig{IncludeThoughts: true, ThinkingLevel: genai.ThinkingLevelLow}
		case ThinkingMedium:
			return &genai.ThinkingConfig{IncludeThoughts: true, ThinkingLevel: genai.ThinkingLevelMedium}
		case ThinkingHigh:
			return &genai.ThinkingConfig{IncludeThoughts: true, ThinkingLevel: genai.ThinkingLevelHigh}
		}
	}
	return nil
}

// Package logging — LLM I/O tracing subsystem.
//
// When trace_llm_io is explicitly enabled in the logging config, this logger captures
// the FULL prompt package (system prompt, conversation history, user prompt)
// and raw LLM responses to a dedicated log file:
//
//	.nerd/logs/<runPrefix>_llm_io.log  (falls back to .nerd/logs/YYYY-MM-DD_llm_io.log when run prefix is empty)
//
// This is invaluable for debugging perception/articulation prompt quality,
// token usage, and understanding what the LLM actually sees vs what we think
// it sees.
//
// Everything written here passes through RedactSecrets first (see redact.go).
// A prompt package is assembled from tool output, file contents, and error
// strings — all places an API key legitimately appears — and this file is the
// one artifact of a run that contains those verbatim. Set
// `logging.trace_llm_io_raw: true` to disable redaction when a masked value is
// itself the bug being chased.
package logging

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// llmIOLogger handles dedicated LLM I/O trace logging.
type llmIOLogger struct {
	mu      sync.Mutex
	logger  *log.Logger
	file    *rotatingFile
	enabled bool
}

// initMu guards the binding and the current sink pointer. An in-flight write
// keeps its own sink pointer, whose mutex guards writing and closure.
var llmIO *llmIOLogger

// LLMMessage represents a single message in the conversation history.
type LLMMessage struct {
	Role    string // "user", "assistant", "system"
	Content string
}

// llmIOForWrite lazily opens the current workspace's trace. Disabled probes
// before setup leave initialization available. An open failure or an
// explicit close is remembered until the workspace binding changes.
func llmIOForWrite() *llmIOLogger {
	initMu.Lock()
	defer initMu.Unlock()
	configMu.RLock()
	enabled := config.TraceLLMIO
	configMu.RUnlock()
	if !enabled || logsDir == "" {
		return nil
	}
	if llmIO != nil {
		if llmIO.enabled {
			return llmIO
		}
		return nil
	}

	llmIO = &llmIOLogger{}
	prefix := currentRunPrefix()
	if prefix == "" {
		prefix = time.Now().Format("2006-01-02")
	}
	logPath := filepath.Join(logsDir, prefix+"_llm_io.log")
	f, err := openRotatingFile(logPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[logging] Failed to open LLM I/O log: %v\n", err)
		return nil
	}
	llmIO.file = f
	llmIO.logger = log.New(f, "", 0) // Entries format their own headers.
	llmIO.enabled = true

	redaction := "on"
	if rawLLMTraceEnabled() {
		redaction = "OFF (trace_llm_io_raw) — this file may contain credentials"
	}
	Get(CategoryBoot).Info("LLM I/O tracing enabled: %s (secret redaction: %s)", logPath, redaction)
	return llmIO
}

func (l *llmIOLogger) write(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.enabled {
		l.logger.Print(text)
	}
}

// IsLLMIOTracingEnabled returns whether LLM I/O tracing is active.
func IsLLMIOTracingEnabled() bool {
	return llmIOForWrite() != nil
}

// LogLLMRequest logs a full LLM request (system prompt + conversation history + user prompt).
//
// callsite identifies where the call originated (e.g., "perception-transducer",
// "articulation-emitter", "coder-shard").
func LogLLMRequest(callsite string, systemPrompt string, userPrompt string, history []LLMMessage, model string, temperature float64) {
	sink := llmIOForWrite()
	if sink == nil {
		return
	}

	// Redact before formatting, and size the trace off the ORIGINAL text: the
	// char/token counts are what the model actually received, and reporting
	// post-redaction lengths would quietly misreport context usage.
	systemChars, userChars := len(systemPrompt), len(userPrompt)
	systemPrompt = redactTrace(systemPrompt)
	userPrompt = redactTrace(userPrompt)

	now := time.Now().Format("15:04:05.000")
	var sb strings.Builder

	// Header
	sb.WriteString(fmt.Sprintf("\n═══ LLM REQUEST [%s] @ %s ═══\n", callsite, now))
	sb.WriteString(fmt.Sprintf("MODEL: %s\n", model))
	sb.WriteString(fmt.Sprintf("TEMPERATURE: %.2f\n", temperature))

	// System prompt
	sb.WriteString(fmt.Sprintf("SYSTEM PROMPT (%d chars, ~%d tokens):\n", systemChars, systemChars/4))
	sb.WriteString("─── BEGIN SYSTEM PROMPT ───\n")
	sb.WriteString(systemPrompt)
	if !strings.HasSuffix(systemPrompt, "\n") {
		sb.WriteString("\n")
	}
	sb.WriteString("─── END SYSTEM PROMPT ───\n")

	// Conversation history
	if len(history) > 0 {
		sb.WriteString(fmt.Sprintf("CONVERSATION HISTORY (%d turns):\n", len(history)))
		sb.WriteString("─── BEGIN HISTORY ───\n")
		for i, msg := range history {
			role := strings.ToUpper(msg.Role)
			// Whole, not cut at 2000 characters: the trace exists to show what
			// the model saw, and a tool-loop round's steering sits at the end
			// of its last tool result, past where the cut fell.
			sb.WriteString(fmt.Sprintf("[%d][%s] %s\n", i+1, role, redactTrace(msg.Content)))
		}
		sb.WriteString("─── END HISTORY ───\n")
	} else {
		sb.WriteString("CONVERSATION HISTORY: (none)\n")
	}

	// User prompt
	sb.WriteString(fmt.Sprintf("USER PROMPT (%d chars, ~%d tokens):\n", userChars, userChars/4))
	sb.WriteString("─── BEGIN USER PROMPT ───\n")
	sb.WriteString(userPrompt)
	if !strings.HasSuffix(userPrompt, "\n") {
		sb.WriteString("\n")
	}
	sb.WriteString("─── END USER PROMPT ───\n")

	// Total token estimate
	totalChars := systemChars + userChars
	for _, m := range history {
		totalChars += len(m.Content)
	}
	sb.WriteString(fmt.Sprintf("TOTAL ESTIMATED TOKENS: ~%d (%d chars)\n", totalChars/4, totalChars))
	sb.WriteString(fmt.Sprintf("═══ END REQUEST [%s] ═══\n", callsite))

	sink.write(sb.String())
}

// LogLLMResponse logs a full LLM response.
//
// callsite identifies where the call originated. duration is how long the API
// call took. The full raw response is logged without truncation.
func LogLLMResponse(callsite string, response string, duration time.Duration, tokenEstimate int) {
	sink := llmIOForWrite()
	if sink == nil {
		return
	}

	responseChars := len(response)
	response = redactTrace(response)

	now := time.Now().Format("15:04:05.000")
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("\n═══ LLM RESPONSE [%s] @ %s (%dms) ═══\n", callsite, now, duration.Milliseconds()))
	sb.WriteString(fmt.Sprintf("RESPONSE (%d chars, ~%d tokens):\n", responseChars, tokenEstimate))
	sb.WriteString("─── BEGIN RESPONSE ───\n")
	sb.WriteString(response)
	if !strings.HasSuffix(response, "\n") {
		sb.WriteString("\n")
	}
	sb.WriteString("─── END RESPONSE ───\n")
	sb.WriteString(fmt.Sprintf("═══ END RESPONSE [%s] ═══\n", callsite))

	sink.write(sb.String())
}

// LogLLMError logs a failed LLM call with the error details.
func LogLLMError(callsite string, err error, duration time.Duration) {
	sink := llmIOForWrite()
	if sink == nil {
		return
	}

	now := time.Now().Format("15:04:05.000")
	// Provider errors echo the request that failed, headers included — this is
	// the single most likely line in the trace to contain a live key.
	msg := ""
	if err != nil {
		msg = redactTrace(err.Error())
	}
	sink.write(fmt.Sprintf("\n═══ LLM ERROR [%s] @ %s (%dms) ═══\nERROR: %s\n═══ END ERROR [%s] ═══\n",
		callsite, now, duration.Milliseconds(), msg, callsite))
}

// CloseLLMIOLogger closes the LLM I/O log file.
// Call during shutdown cleanup.
func CloseLLMIOLogger() {
	initMu.Lock()
	defer initMu.Unlock()
	closeLLMIOLogger()
}

// Caller holds initMu.
func closeLLMIOLogger() {
	if llmIO != nil && llmIO.file != nil {
		llmIO.mu.Lock()
		defer llmIO.mu.Unlock()
		llmIO.file.Close()
		llmIO.file = nil
		llmIO.enabled = false
	}
}

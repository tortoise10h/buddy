package host

import (
	"os"
	"strings"
)

type HostKind string

const (
	HostRex      HostKind = "rex"
	HostHerdr    HostKind = "herdr"
	HostT3       HostKind = "t3"
	HostOpenCode HostKind = "opencode"
	HostUnknown  HostKind = "unknown"
)

type HostInfo struct {
	Kind    HostKind          `json:"kind"`
	Signals map[string]string `json:"signals"`
	Details string            `json:"details,omitempty"`
}

// RexSignalVars lists the environment variable names that indicate a Rex host environment.
var RexSignalVars = []string{
	"REX_SESSION",
	"REX_BLOCK",
	"TERM_PROGRAM",
	"REX_SERVER",
}

// HerdrSignalVars lists the environment variable names that indicate a Herdr (hc) host environment.
// Inside managed panes, herdr-core sets HC_TERMINAL_ID and HC_TERMINAL_SOCKET (alongside TERM_PROGRAM=ghostty).
// Client-side targeting vars (HC_SESSION, HC_SOCKET) and legacy herdr vars (HERDR_ENV) are intentionally excluded
// to prevent false positives outside hc-hosted panes.
var HerdrSignalVars = []string{
	"HC_TERMINAL_ID",
	"HC_TERMINAL_SOCKET",
}

// T3SignalVars lists the environment variable names that indicate a T3 host environment.
var T3SignalVars = []string{
	"T3CODE_THREAD_ID",
	"T3CODE_CLI_PATH",
	"T3CODE_HOME",
	"T3_ACP_MCP_ENDPOINT",
	"T3_ACP_MCP_AUTHORIZATION",
	"T3_ACP_MCP_NODE",
	"T3_ACP_MCP_ENTRYPOINT",
	"T3_MCP_URL",
	"T3_MCP_BEARER_TOKEN",
	"T3_PI_RUNTIME_MODE",
	"T3_PI_MCP_EXTENSION_PATH",
	"T3_THREAD_ID",
	"TERM_PROGRAM",
	"__CFBundleIdentifier",
	"ANTIGRAVITY_HARNESS_PATH",
	"GEMINI_HOME",
}

// OpenCodeSignalVars lists the environment variable names that indicate an OpenCode host environment.
var OpenCodeSignalVars = []string{
	"OPENCODE_SESSION_ID",
	"OPENCODE",
	"__CFBundleIdentifier",
}

// DetectHostFromEnv is a pure function that inspects the environment using getEnv.
// It never touches the filesystem (~/.t3, ~/.buddy, ~/.local/state/opencode) or makes network calls.
// If multiple signals are detected, the innermost desktop/session host wins deterministically:
// OpenCode > T3 > Herdr > Rex.
func DetectHostFromEnv(getEnv func(string) string) HostInfo {
	if getEnv == nil {
		getEnv = os.Getenv
	}

	signals := make(map[string]string)
	rexMatches := make(map[string]string)
	herdrMatches := make(map[string]string)
	t3Matches := make(map[string]string)
	openCodeMatches := make(map[string]string)

	for _, v := range RexSignalVars {
		val := getEnv(v)
		if val == "" {
			continue
		}
		if v == "TERM_PROGRAM" {
			if val == "rex" {
				rexMatches[v] = val
				signals[v] = val
			}
			continue
		}
		rexMatches[v] = val
		signals[v] = val
	}

	for _, v := range HerdrSignalVars {
		val := getEnv(v)
		if val == "" {
			continue
		}
		herdrMatches[v] = val
		signals[v] = val
	}

	for _, v := range T3SignalVars {
		val := getEnv(v)
		if val == "" {
			continue
		}
		if v == "TERM_PROGRAM" {
			if val == "t3code" {
				t3Matches[v] = val
				signals[v] = val
			}
			continue
		}
		if v == "__CFBundleIdentifier" {
			if val == "com.t3tools.t3code" || strings.HasPrefix(val, "com.t3tools.t3code.") {
				t3Matches[v] = val
				signals[v] = val
			}
			continue
		}
		if v == "ANTIGRAVITY_HARNESS_PATH" || v == "GEMINI_HOME" {
			if strings.Contains(val, "/.t3/") || strings.Contains(val, "\\.t3\\") {
				t3Matches[v] = val
				signals[v] = val
			}
			continue
		}
		t3Matches[v] = val
		signals[v] = val
	}

	for _, v := range OpenCodeSignalVars {
		val := getEnv(v)
		if val == "" {
			continue
		}
		if v == "__CFBundleIdentifier" {
			if val == "ai.opencode.desktop" || strings.HasPrefix(val, "ai.opencode.desktop.") {
				openCodeMatches[v] = val
				signals[v] = val
			}
			continue
		}
		openCodeMatches[v] = val
		signals[v] = val
	}

	if len(openCodeMatches) > 0 {
		details := "detected OpenCode host environment"
		if len(rexMatches) > 0 || len(herdrMatches) > 0 || len(t3Matches) > 0 {
			details = "conflicting host signals detected; OpenCode selected as innermost context"
		}
		return HostInfo{
			Kind:    HostOpenCode,
			Signals: signals,
			Details: details,
		}
	}

	if len(t3Matches) > 0 {
		details := "detected T3 host environment"
		switch {
		case len(rexMatches) > 0 && len(herdrMatches) > 0:
			details = "conflicting host signals detected; T3 selected as innermost context"
		case len(rexMatches) > 0:
			details = "conflicting Rex and T3 signals detected; T3 selected as innermost context"
		case len(herdrMatches) > 0:
			details = "conflicting Herdr and T3 signals detected; T3 selected as innermost context"
		}
		return HostInfo{
			Kind:    HostT3,
			Signals: signals,
			Details: details,
		}
	}

	if len(herdrMatches) > 0 {
		details := "detected Herdr host environment"
		if len(rexMatches) > 0 {
			details = "conflicting Rex and Herdr signals detected; Herdr selected as innermost context"
		}
		return HostInfo{
			Kind:    HostHerdr,
			Signals: signals,
			Details: details,
		}
	}

	if len(rexMatches) > 0 {
		return HostInfo{
			Kind:    HostRex,
			Signals: signals,
			Details: "detected Rex host environment",
		}
	}

	return HostInfo{
		Kind:    HostUnknown,
		Signals: signals,
		Details: "no known host signals detected",
	}
}

// DetectCurrentHost returns HostInfo based on the current process environment.
func DetectCurrentHost() HostInfo {
	return DetectHostFromEnv(os.Getenv)
}

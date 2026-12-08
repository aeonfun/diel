package tui

import (
	"strings"
	"testing"
)

func TestRecoveryAndExportCommandsConfirmBeforeWriting(t *testing.T) {
	for _, tc := range []struct{ command, kind string }{
		{"/fetch --unpublished", "fetch-unpublished"},
		{"/update continue", "update-continue"},
		{"/update abort", "update-abort"},
		{"/update rollback", "update-rollback"},
		{"/langfuse sync", "langfuse-sync"},
		{"/daemon install", "daemon-install"},
		{"/daemon uninstall", "daemon-uninstall"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			m := newChatModel(t)
			tm, cmd := m.execSlash(tc.command)
			m = tm.(model)
			if cmd != nil || !m.confirmActive || m.confirmKind != tc.kind || m.inflight != 0 {
				t.Fatalf("%q: confirm=%v kind=%q inflight=%d cmd=%v", tc.command, m.confirmActive, m.confirmKind, m.inflight, cmd)
			}
		})
	}
}

func TestParityMutationsRejectSurplusArguments(t *testing.T) {
	for _, command := range []string{
		"/provider unpause anthropic extra",
		"/circuit reset digest extra",
		"/outbound approve abc extra",
		"/wake now extra",
		"/pull extra",
		"/run-due extra",
		"/run-due-skills extra",
	} {
		t.Run(command, func(t *testing.T) {
			m := newChatModel(t)
			tm, cmd := m.execSlash(command)
			m = tm.(model)
			if cmd != nil || m.inflight != 0 || m.confirmActive || !strings.Contains(strings.Join(m.chatLog, "\n"), "usage:") {
				t.Fatalf("%q should be rejected before dispatch", command)
			}
		})
	}
}

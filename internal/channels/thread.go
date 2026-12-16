package channels

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aeonfun/diel/internal/ledger"
)

// Threading (§13): adapters group related messages into a channel thread. The
// durable state is the id of the last message sent under a (channel, thread-key)
// pair, so the next message on that key replies to it and the two visibly chain.
// It lives under the workspace so threading survives a restart.

func threadStatePath(workspace, channel, key string) string {
	return filepath.Join(workspace, "memory", "threads", channel+"_"+sanitizeKey(key)+".json")
}

func sanitizeKey(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(key)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

type threadState struct {
	LastMessageID int64 `json:"last_message_id"`
}

// lastMessageID returns the id of the previous message on this thread key, or 0
// when there is none (or when workspace/key is unset, which disables threading).
func lastMessageID(workspace, channel, key string) int64 {
	if workspace == "" || strings.TrimSpace(key) == "" {
		return 0
	}
	b, err := os.ReadFile(threadStatePath(workspace, channel, key))
	if err != nil {
		return 0
	}
	var st threadState
	if json.Unmarshal(b, &st) != nil {
		return 0
	}
	return st.LastMessageID
}

// saveMessageID records the id of the message just sent so the next message on
// this thread key can reply to it.
func saveMessageID(workspace, channel, key string, id int64) error {
	if workspace == "" || strings.TrimSpace(key) == "" || id == 0 {
		return nil
	}
	raw, err := json.Marshal(threadState{LastMessageID: id})
	if err != nil {
		return err
	}
	return ledger.WriteFileAtomic(threadStatePath(workspace, channel, key), raw, 0o644)
}

// telegramTopicID resolves a Telegram forum topic (message_thread_id) for a
// thread key from the environment: a per-key TELEGRAM_THREAD_<KEY> wins, else the
// single default TELEGRAM_MESSAGE_THREAD_ID. Zero means no forum topic. <KEY> is
// the thread key (a skill name, or update, sync, unpublished) upper-cased, with
// every character but a letter or digit as _, so it is a valid env and secret
// name (TELEGRAM_THREAD_DAILY_BRIEF for daily-brief).
func telegramTopicID(key string) int64 {
	if k := strings.TrimSpace(key); k != "" {
		if v := os.Getenv(TelegramThreadEnv(k)); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				return n
			}
		}
	}
	if v := os.Getenv(TelegramTopicEnv); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return 0
}

// TelegramTopicEnv is the default Telegram forum topic every message goes to.
const TelegramTopicEnv = "TELEGRAM_MESSAGE_THREAD_ID"

// TelegramThreadEnv is the env name of the forum topic for thread key, which
// wins over TelegramTopicEnv for that key's messages.
func TelegramThreadEnv(key string) string {
	return "TELEGRAM_THREAD_" + strings.ToUpper(strings.ReplaceAll(sanitizeKey(key), "-", "_"))
}

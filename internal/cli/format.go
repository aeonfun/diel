package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/aeonfun/aeon-next/internal/channels"
)

const formatUsage = "usage: aeon format --channel telegram|slack [--title T] [--severity info|warn|error] [--json] [--rich] [--footer TEXT] <file|->"

// cmdFormat previews what a markdown result becomes on a channel, without
// sending anything: the Telegram HTML parts (or, with --rich, the rich message
// blocks), or the Slack webhook payload. It reads the same converters the
// delivery path uses.
func cmdFormat(args []string) int {
	return runFormat(args, os.Stdin, os.Stdout)
}

func runFormat(args []string, stdin io.Reader, stdout io.Writer) int {
	channel, title, src, footer := "", "", "", ""
	sev := channels.Info
	asJSON, rich := false, false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--channel", "--title", "--severity", "--footer":
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "%s needs a value\n", a)
				return 2
			}
			i++
			switch a {
			case "--channel":
				channel = args[i]
			case "--title":
				title = args[i]
			case "--footer":
				footer = args[i]
			default:
				sev = channels.Severity(args[i])
				if sev != channels.Info && sev != channels.Warn && sev != channels.Error {
					fmt.Fprintf(os.Stderr, "--severity %q: want info, warn or error\n", args[i])
					return 2
				}
			}
		case "--json":
			asJSON = true
		case "--rich":
			rich = true
		default:
			if src != "" || (strings.HasPrefix(a, "-") && a != "-") {
				fmt.Fprintln(os.Stderr, formatUsage)
				return 2
			}
			src = a
		}
	}
	if channel != "" && channel != "telegram" && channel != "slack" {
		fmt.Fprintf(os.Stderr, "unknown channel %q: want telegram or slack\n%s\n", channel, formatUsage)
		return 2
	}
	if rich && channel != "telegram" {
		fmt.Fprintf(os.Stderr, "--rich applies to --channel telegram only\n%s\n", formatUsage)
		return 2
	}
	if src == "" || channel == "" {
		fmt.Fprintln(os.Stderr, formatUsage)
		return 2
	}
	var raw []byte
	var err error
	if src == "-" {
		raw, err = io.ReadAll(stdin)
	} else {
		raw, err = os.ReadFile(src)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "read %s: %v\n", src, err)
		return 1
	}
	md := string(raw)
	if channel == "slack" {
		p := channels.SlackPayload(channels.Message{Title: title, Body: md, Severity: sev})
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if !asJSON {
			enc.SetIndent("", "  ")
		}
		if err := enc.Encode(p); err != nil {
			fmt.Fprintf(os.Stderr, "encode: %v\n", err)
			return 1
		}
		return 0
	}
	if rich {
		blocks, reason := channels.RenderTelegramRich(title, md, footer, sev)
		if reason != "" {
			fmt.Fprintf(stdout, "not sent as a rich message (%s); sent as HTML parts instead\n", reason)
			return 0
		}
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if !asJSON {
			enc.SetIndent("", "  ")
		}
		if err := enc.Encode(map[string]any{"rich_message": map[string]any{"blocks": blocks}}); err != nil {
			fmt.Fprintf(os.Stderr, "encode: %v\n", err)
			return 1
		}
		return 0
	}
	parts := channels.TelegramParts(channels.RenderTelegram(title, md, sev))
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(parts); err != nil {
			fmt.Fprintf(os.Stderr, "encode: %v\n", err)
			return 1
		}
		return 0
	}
	for i, p := range parts {
		if len(parts) > 1 {
			fmt.Fprintf(stdout, "----- part %d/%d (%d bytes) -----\n", i+1, len(parts), len(p))
		}
		fmt.Fprintln(stdout, p)
	}
	return 0
}

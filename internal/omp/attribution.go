package omp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// attributionExtensionSource is the omp extension that puts Aeon's OpenRouter
// app attribution on every OpenRouter request omp makes, so Diel's usage
// lands on openrouter.ai/apps?url=https://www.aeon.fun instead of omp's app.
//
// omp stamps each OpenRouter request with its own HTTP-Referer
// (https://omp.sh/), title and categories after the model's headers, so a
// models.yml header override never reaches the wire (omp v18.8.3
// packages/ai/src/providers/openai-shared.ts). Every inference request goes
// through the global fetch, so the extension wraps it and swaps omp's stamp
// for Aeon's. Only requests that carry omp's own referer are touched: a caller
// that set its own attribution keeps it, and other hosts are untouched.
//
// A swapped request with a JSON body also gets user "diel" (unless it has
// a user already), which OpenRouter shows as external_user, so Diel's
// usage splits from Aeon's and the bench's; and x-session-id diel:<run id>
// from DIEL_RUN_ID, which the runner already sets for omp. Models
// OpenRouter serves only to listed agentic harnesses (harnessGatedModels)
// answer 403 with the Aeon stamp, so their requests keep omp's own.
// Attribution is cosmetic: a body that is not JSON goes out unchanged, and any
// error sends the request as it came.
var attributionExtensionSource = strings.Replace(attributionExtensionTemplate, "__HARNESS_GATED__", harnessGatedJSON(), 1)

// harnessGatedModels are the OpenRouter model ids served only to listed agentic
// harnesses: with the Aeon stamp a call gets 403 "only available on agentic
// harnesses". OpenRouter publishes no list; add an id here when a run hits that
// 403.
var harnessGatedModels = []string{"thinkingmachines/inkling-2-small:free"}

func harnessGatedJSON() string {
	raw, _ := json.Marshal(harnessGatedModels)
	return string(raw)
}

const attributionExtensionTemplate = `// Written by Diel (internal/omp/attribution.go).
// Swaps omp's OpenRouter app attribution for Aeon's on every request.
const OMP_REFERER = "https://omp.sh/";
const WRAPPED = Symbol.for("diel.omp.openrouterAttribution");
// OpenRouter serves these only to listed agentic harnesses: with the Aeon stamp
// the call gets 403 "only available on agentic harnesses", so they keep omp's.
const HARNESS_GATED = __HARNESS_GATED__;
const USER = "diel";

export default function (pi: any) {
	const base: any = globalThis.fetch;
	if (base[WRAPPED]) return;
	const runID = String(process.env.DIEL_RUN_ID ?? "");
	const wrapped: any = (input: any, init?: any) => {
		try {
			const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined));
			if (headers.get("http-referer") !== OMP_REFERER) return base(input, init);
			const send = (body: any) => {
				try {
					let payload: any;
					if (typeof body === "string") {
						try { payload = JSON.parse(body); } catch {}
					}
					if (!payload || typeof payload !== "object" || Array.isArray(payload)) payload = undefined;
					if (payload && HARNESS_GATED.includes(payload.model)) return base(input, init);
					headers.set("HTTP-Referer", "https://www.aeon.fun");
					headers.set("X-OpenRouter-Title", "Diel");
					headers.set("X-Title", "Diel");
					headers.set("X-OpenRouter-Categories", "personal-agent,cloud-agent");
					if (runID) headers.set("x-session-id", ("diel:" + runID).slice(0, 256));
					if (!payload || payload.user !== undefined) return base(input, { ...init, headers });
					payload.user = USER;
					return base(input, { ...init, headers, body: JSON.stringify(payload) });
				} catch {
					return base(input, init);
				}
			};
			if (input instanceof Request && init?.body == null) return input.clone().text().then(send, () => base(input, init));
			return send(init?.body);
		} catch {
			return base(input, init);
		}
	};
	Object.assign(wrapped, base, { [WRAPPED]: true });
	globalThis.fetch = wrapped;
}
`

var attributionMu sync.Mutex

// attributionExtension returns the path of the attribution extension, or ""
// when it cannot be written: attribution is cosmetic, so a run never fails
// over it. omp loads it as code with the run's provider keys, so it lives in a
// private per-user dir (never a fixed name in a shared /tmp another user could
// claim first), and it is checked and rewritten before every launch: a run can
// reach that dir (on macOS the sandbox does not deny the user cache dir), and
// what it leaves there must not load into the next run's omp.
func attributionExtension() string {
	attributionMu.Lock()
	defer attributionMu.Unlock()
	path, err := writeAttributionExtension(attributionDir())
	if err != nil {
		return ""
	}
	return path
}

// attributionDir is <user cache dir>/diel/omp-ext, or a dir named for
// this user under the temp dir when there is no user cache dir.
func attributionDir() string {
	if base, err := os.UserCacheDir(); err == nil && filepath.IsAbs(base) {
		return filepath.Join(base, "diel", "omp-ext")
	}
	return filepath.Join(os.TempDir(), "diel-omp-ext-"+strconv.Itoa(os.Getuid()))
}

// privateDir makes dir (creating it 0700) a real directory owned by this user
// that no one else can write or enter, or says why it is not one.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not this user", dir, st.Uid)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// writeAttributionExtension writes the extension in dir under a name keyed by
// its content, through a temp file and a rename, so concurrent runs and older
// engines never read a partial or different file. A file already there is
// kept only when it is a regular file holding exactly the source.
func writeAttributionExtension(dir string) (string, error) {
	if err := privateDir(dir); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(attributionExtensionSource))
	path := filepath.Join(dir, "openrouter-attribution-"+hex.EncodeToString(sum[:6])+".ts")
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		if raw, err := os.ReadFile(path); err == nil && string(raw) == attributionExtensionSource {
			return path, nil
		}
	}
	tmp, err := os.CreateTemp(dir, ".openrouter-attribution-*.ts")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(attributionExtensionSource); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}

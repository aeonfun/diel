package omp

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// CyberAccessPrograms are the codex cyber access programs a skill can ask for
// (skill.toml cyber_access_program): the Responses API wire values codex exec
// sends for --cyber-access-program (codex-rs codex-api AccessPrograms).
// standard is the server default; daybreak_blue and daybreak_red are OpenAI's
// Daybreak (Trusted Access for Cyber) tiers, which the account must hold.
var CyberAccessPrograms = []string{"standard", "daybreak_blue", "daybreak_red"}

// ValidCyberAccessProgram reports whether p is empty (no request) or one of
// CyberAccessPrograms.
func ValidCyberAccessProgram(p string) bool {
	return p == "" || slices.Contains(CyberAccessPrograms, p)
}

// AccessProgramExtensionName is the file WriteAccessProgramExtension writes.
const AccessProgramExtensionName = "access-program.ts"

// WriteAccessProgramExtension writes, in dir, the omp extension that asks the
// Codex backend for program on every openai-codex request of the run, and
// returns its path for Request.Extensions.
//
// Codex takes the program as a request field, access_programs: {cyber: ...},
// not as a model. omp v18.8.3 sets that field by itself only when its Codex
// model cache says the logged-in account may use daybreak_blue on the model,
// and a run on a fresh omp home (every Actions run) has no such cache entry,
// so omp sends nothing and codex refuses security work (code=cyber_policy).
// The extension sets it on the outgoing payload through omp's
// before_provider_request hook, which runs after omp's own choice, for the
// main session and every task child (they inherit the parent's extensions).
// Requests to other providers are left alone, so a cascade to another
// provider is unaffected.
//
// The hook returns a copy rather than editing the payload in place. On a
// rejection (a model the program is not open to, e.g. gpt-6.1-sol with
// daybreak_blue: 403 "Daybreak isn't available for this model") omp replays
// without the field only when its own request body carried it, by deleting
// it there; an in-place edit would make omp's body carry ours and the hook
// would put it back on every replay. With a copy the run fails at once with
// the server's message (Classify: refusal), instead of looping or quietly
// running without the program.
func WriteAccessProgramExtension(dir, program string) (string, error) {
	if program == "" || !ValidCyberAccessProgram(program) {
		return "", fmt.Errorf("cyber access program %q is not one of %v", program, CyberAccessPrograms)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, AccessProgramExtensionName)
	if err := os.WriteFile(path, []byte(accessProgramExtension(program)), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// accessProgramExtension is the extension source for program. The program is
// one of CyberAccessPrograms and is quoted as a JS string literal.
func accessProgramExtension(program string) string {
	return `// Written by Aeon Next for one omp run (internal/omp/accessprogram.go).
// Asks the Codex backend for a cyber access program on every openai-codex
// request: access_programs.cyber, the field codex exec --cyber-access-program
// sends.
const PROGRAM = ` + strconv.Quote(program) + `;

export default function (pi: any) {
	pi.on("before_provider_request", (event: any, ctx: any) => {
		if (ctx?.model?.api !== "openai-codex-responses") return undefined;
		const payload = event?.payload;
		if (!payload || typeof payload !== "object" || Array.isArray(payload)) return undefined;
		return { ...payload, access_programs: { cyber: PROGRAM } };
	});
}
`
}

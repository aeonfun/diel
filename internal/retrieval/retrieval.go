// Package retrieval is a small, dependency-free search index over an Aeon Next
// workspace's markdown knowledge (memory/, skills/, and the root contract files).
// It is the "retrieval slot" of the run contract: a skill or an operator asks a
// natural-language question and gets back the handful of memory notes most likely
// to answer it, ranked, with a snippet - instead of re-reading the whole tree.
//
// The index is Keyword, a BM25 ranker over tokenized document terms with a
// title/path boost. BM25 is used (not raw term frequency) so a note that merely
// mentions a common word does not outrank a short note that is actually about
// the query, and so a rare query term counts for more than a frequent one.
// Everything is in-memory and pure Go: building the index is a filesystem walk,
// a search is arithmetic over maps, and there is no network, model, or external
// service in the path.
package retrieval

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

// Hit is one ranked result. Snippet is a short window of the document text around
// the first query match, whitespace-collapsed, for display without opening the file.
type Hit struct {
	Path    string
	Title   string
	Snippet string
	Score   float64
}

// maxDocBytes caps how much of a single file is indexed. A note that large is not
// an atomic memory; reading all of it would skew the average document length and
// the BM25 normalization for every other document.
const maxDocBytes = 1 << 20 // 1 MiB

// DefaultRoots are the workspace-relative locations worth indexing: git-backed
// memory, the skills' own instructions, and the root-level contract files. ws is
// the workspace directory; a missing root is skipped by Index, not an error.
func DefaultRoots(ws string) []string {
	return []string{
		filepath.Join(ws, "memory"),
		filepath.Join(ws, "skills"),
		filepath.Join(ws, "soul"),
		filepath.Join(ws, "STRATEGY.md"),
		filepath.Join(ws, "AGENTS.md"),
	}
}

type doc struct {
	path   string
	title  string
	text   string
	tf     map[string]int // term -> frequency in this doc (title terms double-weighted)
	length int            // total term count, for BM25 length normalization
}

// Keyword is a BM25 index over markdown documents. Zero value is an empty,
// usable index (Search returns nothing); use Index to populate one.
type Keyword struct {
	docs  []doc
	df    map[string]int // term -> number of docs containing it
	avgdl float64        // average document length in terms
}

// BM25 free parameters. k1 controls term-frequency saturation; b controls how
// much document length is penalized. These are the standard, well-behaved defaults.
const (
	bm25K1 = 1.5
	bm25B  = 0.75
)

// Index walks each root and builds a Keyword index over the markdown files found.
// A root may be a single file or a directory (walked recursively, skipping dotdirs
// like .git). Missing roots are skipped silently so a caller can pass the full
// DefaultRoots set without stat-ing each first. The only error returned is a walk
// error that is not "does not exist".
func Index(roots ...string) (*Keyword, error) {
	k := &Keyword{df: map[string]int{}}
	seen := map[string]bool{}
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if !info.IsDir() {
			k.add(root, seen)
			continue
		}
		err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != root && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if isMarkdown(d.Name()) {
				k.add(p, seen)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	k.finalize()
	return k, nil
}

func isMarkdown(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".md" || ext == ".markdown"
}

// add reads one file and appends it as a document. A file already seen (a root
// that overlaps another, or a duplicate path) is skipped so its terms are not
// double-counted. An unreadable or over-large file is skipped, not fatal.
func (k *Keyword) add(path string, seen map[string]bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if seen[abs] {
		return
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() > maxDocBytes {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	seen[abs] = true
	text := string(b)
	title := firstHeading(text)
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	tf := map[string]int{}
	length := 0
	for _, t := range tokenize(text) {
		tf[t]++
		length++
	}
	// Weight title terms so a note titled for the query outranks one that only
	// mentions it in the body. Counting title terms twice (once from the body
	// scan above, once here) is the whole mechanism.
	for _, t := range tokenize(title) {
		tf[t]++
		length++
	}
	if length == 0 {
		return
	}
	for t := range tf {
		k.df[t]++
	}
	k.docs = append(k.docs, doc{path: path, title: title, text: text, tf: tf, length: length})
}

func (k *Keyword) finalize() {
	total := 0
	for _, d := range k.docs {
		total += d.length
	}
	if len(k.docs) > 0 {
		k.avgdl = float64(total) / float64(len(k.docs))
	}
}

// Len is the number of indexed documents. Zero means nothing to recall yet.
func (k *Keyword) Len() int { return len(k.docs) }

// Search ranks documents by BM25 over the query's terms and returns the top k.
// Documents matching no query term score zero and are dropped. Ties break by path
// so results are deterministic across runs.
func (k *Keyword) Search(query string, topK int) []Hit {
	terms := tokenize(query)
	if len(terms) == 0 || len(k.docs) == 0 {
		return nil
	}
	n := float64(len(k.docs))
	type scored struct {
		idx   int
		score float64
	}
	var ranked []scored
	for i := range k.docs {
		d := &k.docs[i]
		var s float64
		for _, t := range terms {
			tf, ok := d.tf[t]
			if !ok {
				continue
			}
			df := k.df[t]
			// BM25 idf: rare terms weigh more; the +0.5 smoothing keeps a term
			// present in every doc from going negative.
			idf := math.Log(1 + (n-float64(df)+0.5)/(float64(df)+0.5))
			norm := float64(tf) * (bm25K1 + 1) /
				(float64(tf) + bm25K1*(1-bm25B+bm25B*float64(d.length)/k.avgdl))
			s += idf * norm
		}
		if s > 0 {
			ranked = append(ranked, scored{i, s})
		}
	}
	sort.Slice(ranked, func(a, b int) bool {
		if ranked[a].score != ranked[b].score {
			return ranked[a].score > ranked[b].score
		}
		return k.docs[ranked[a].idx].path < k.docs[ranked[b].idx].path
	})
	if topK > 0 && len(ranked) > topK {
		ranked = ranked[:topK]
	}
	hits := make([]Hit, 0, len(ranked))
	for _, r := range ranked {
		d := &k.docs[r.idx]
		hits = append(hits, Hit{
			Path:    d.path,
			Title:   d.title,
			Snippet: snippet(d.text, terms),
			Score:   r.score,
		})
	}
	return hits
}

// stopwords are function words carried by nearly every note; indexing them adds
// noise (a query "the memory" should match on "memory", not "the"). The set is
// deliberately tiny - aggressive stopword lists hurt recall on short technical notes.
var stopwords = map[string]bool{
	"the": true, "and": true, "for": true, "are": true, "was": true, "with": true,
	"that": true, "this": true, "from": true, "into": true, "has": true, "have": true,
	"not": true, "but": true, "you": true, "your": true, "its": true, "it's": true,
}

// tokenize lowercases, splits on any non-alphanumeric rune, and drops one-character
// tokens and stopwords. It is the single tokenizer used for both indexing and
// querying, so the two always agree on what a "term" is.
func tokenize(s string) []string {
	fields := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	out := fields[:0]
	for _, f := range fields {
		if len(f) < 2 || stopwords[f] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// firstHeading returns the text of the first markdown ATX heading (a line starting
// with '#'), or "" if the document has none in its first several lines.
func firstHeading(text string) string {
	lines := strings.SplitN(text, "\n", 40)
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "#") {
			return strings.TrimSpace(strings.TrimLeft(t, "# "))
		}
	}
	return ""
}

// snippet returns a short, whitespace-collapsed window of text centered on the
// first occurrence of any query term, so a hit shows why it matched. It falls back
// to the head of the document when no term is found in the raw text (a term can be
// in the tokenized title only).
func snippet(text string, terms []string) string {
	const window = 200
	flat := strings.Join(strings.Fields(text), " ")
	lower := strings.ToLower(flat)
	best := -1
	for _, t := range terms {
		if i := strings.Index(lower, t); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	if best < 0 {
		if len(flat) > window {
			return flat[:window] + "..."
		}
		return flat
	}
	start := best - window/3
	if start < 0 {
		start = 0
	}
	end := start + window
	if end > len(flat) {
		end = len(flat)
	}
	out := flat[start:end]
	if start > 0 {
		out = "..." + out
	}
	if end < len(flat) {
		out += "..."
	}
	return out
}

package omp

import "strings"

// ModelSwap describes a run where omp answered on a different model than the
// explicit provider/model it was given (asked), going by the model the stream
// reports (Result.ActualModel), or returns "" when it did not or when no
// explicit model was passed, so omp's own pick is not a swap. omp v18.6.3 ran
// claude-haiku-4-5 for a --model anthropic/claude-haiku-5-5 it did not list and
// said so only in the stream.
func ModelSwap(asked, reported string) string {
	if !strings.Contains(asked, "/") || reported == "" || strings.EqualFold(asked, reported) {
		return ""
	}
	return "omp ran " + reported + " for --model " + asked + " (not in its model catalog, so it picked a near match)"
}

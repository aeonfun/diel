// Package resumable downloads a large file over a slow or flaky link: nothing
// bounds the whole transfer, only the wait for response headers and any stretch
// with no bytes. The partial file is kept across failures and the next request
// asks for the rest with a Range header. It serves the omp fetch (#548) and the
// engine self-update (#580).
package resumable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// DefaultMaxBytes is the most a download may write unless Options says
// otherwise: far above any release asset, low enough that a broken or hostile
// server cannot fill the disk.
const DefaultMaxBytes = 512 << 20

// Options bound a download. The zero value of a field is replaced by the
// default below, so tests can shrink one without restating the rest.
type Options struct {
	// HeaderTimeout is how long to wait for response headers.
	HeaderTimeout time.Duration
	// IdleTimeout is how long a response may go without a byte.
	IdleTimeout time.Duration
	// Attempts is how many requests are made before giving up.
	Attempts int
	// Backoff is the wait before the second attempt; it doubles after that.
	Backoff time.Duration
	// MaxBytes is the most the finished file may hold.
	MaxBytes int64
}

func (o Options) withDefaults() Options {
	if o.HeaderTimeout == 0 {
		o.HeaderTimeout = 60 * time.Second
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = 60 * time.Second
	}
	if o.Attempts == 0 {
		o.Attempts = 5
	}
	if o.Backoff == 0 {
		o.Backoff = 2 * time.Second
	}
	if o.MaxBytes == 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	return o
}

// NewRequest builds the request for one attempt. It is called again for every
// attempt because the signed address a release asset redirects to expires; a
// fresh request gets a fresh one. Range is added by Download.
type NewRequest func() (*http.Request, error)

// PermanentError is a response retrying cannot fix, such as a 404.
type PermanentError struct{ Status string }

func (e PermanentError) Error() string { return e.Status }

// errMore says a 206 delivered the range it promised but the file goes on: ask
// again at once for the rest. It never costs an attempt because the part grew.
var errMore = errors.New("range delivered, more to fetch")

// Download fetches into part, appending to what is already there when the
// server honours a Range request and starting over when it sends the whole file.
// progress, when not nil, is called as bytes arrive with the bytes held so far
// (a resumed download starts above zero) and the total, or -1 when unknown.
// A PermanentError stops the retries, and so does ctx ending (Ctrl-C): then
// the error wraps ctx.Err() and the part is kept. The caller checks the
// finished file.
func Download(ctx context.Context, o Options, newReq NewRequest, part string, progress func(done, total int64)) error {
	o = o.withDefaults()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = o.HeaderTimeout
	client := &http.Client{Transport: tr}
	defer tr.CloseIdleConnections()

	// total is the file size learned from an earlier response, -1 until known.
	// A later answer naming a different size means the file changed underneath.
	total := int64(-1)
	var lastErr error
	for attempt := 0; attempt < o.Attempts; {
		if err := ctx.Err(); err != nil {
			return stopped(err, lastErr)
		}
		lastErr = downloadPart(ctx, client, newReq, part, progress, o, &total)
		if lastErr == nil {
			return nil
		}
		if errors.Is(lastErr, errMore) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return stopped(err, lastErr)
		}
		var perm PermanentError
		if errors.As(lastErr, &perm) {
			break
		}
		attempt++
		if attempt == o.Attempts {
			break
		}
		t := time.NewTimer(o.Backoff << (attempt - 1))
		select {
		case <-ctx.Done():
			t.Stop()
			return stopped(ctx.Err(), lastErr)
		case <-t.C:
		}
	}
	return lastErr
}

// stopped is the error when ctx ends: it wraps the context error so callers
// can tell a cancel from a failure, and names the attempt it cut short.
func stopped(ctxErr, last error) error {
	if last == nil || errors.Is(last, ctxErr) {
		return fmt.Errorf("download stopped: %w", ctxErr)
	}
	return fmt.Errorf("download stopped: %w (last attempt: %v)", ctxErr, last)
}

// downloadPart makes one request and writes what arrives to part: appended after
// the bytes already there when the server answers 206, from the start on 200.
// known is the file size learned so far (-1 when unknown) and is updated.
func downloadPart(parent context.Context, client *http.Client, newReq NewRequest, part string, progress func(done, total int64), o Options, known *int64) error {
	var offset int64
	if st, err := os.Stat(part); err == nil {
		offset = st.Size()
	}
	if offset > o.MaxBytes {
		os.Remove(part)
		return PermanentError{fmt.Sprintf("%s holds %d bytes, over the %d byte limit", filepath.Base(part), offset, o.MaxBytes)}
	}
	req, err := newReq()
	if err != nil {
		return PermanentError{err.Error()}
	}
	// Cancelling the caller's context (Ctrl-C) cancels the request; the idle timer
	// below cancels it too when the connection goes quiet. The request's own
	// context still counts.
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer context.AfterFunc(req.Context(), cancel)()
	req = req.WithContext(ctx)
	if offset > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var f *os.File
	total := int64(-1)
	// want is how many body bytes this response should carry, -1 when unknown.
	want := int64(-1)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		cr := resp.Header.Get("Content-Range")
		start, end, size, ok := parseContentRange(cr)
		if !ok || start != offset || (size >= 0 && end >= size) {
			// Not the range asked for: the bytes cannot be placed, so drop the
			// part and let the next attempt start clean.
			os.Remove(part)
			return fmt.Errorf("server answered range %q for offset %d", cr, offset)
		}
		if size >= 0 && *known >= 0 && size != *known {
			// The file changed between responses; what is held belongs to the
			// old one.
			os.Remove(part)
			was := *known
			*known = -1
			return fmt.Errorf("server answered size %d after %d; starting over", size, was)
		}
		if end+1 > o.MaxBytes || size > o.MaxBytes {
			os.Remove(part)
			return PermanentError{fmt.Sprintf("file is larger than the %d byte limit (%s)", o.MaxBytes, cr)}
		}
		if size >= 0 {
			*known = size
		}
		total, want = size, end-start+1
		f, err = os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	case http.StatusOK:
		offset = 0
		total = resp.ContentLength
		if total > o.MaxBytes {
			os.Remove(part)
			return PermanentError{fmt.Sprintf("file is %d bytes, over the %d byte limit", total, o.MaxBytes)}
		}
		*known, want = total, total
		f, err = os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	case http.StatusRequestedRangeNotSatisfiable:
		if offset > 0 {
			// The part already holds every byte; the caller's checksum decides.
			return nil
		}
		return PermanentError{resp.Status}
	default:
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusForbidden {
			// 403 is what an expired signed address answers; a fresh request
			// gets a fresh one.
			return errors.New(resp.Status)
		}
		return PermanentError{resp.Status}
	}
	if err != nil {
		return err
	}

	// Read at most the bytes this response declared, and never past the size
	// limit: one extra byte past the limit is read only to detect it.
	limit := o.MaxBytes - offset + 1
	if want >= 0 && want < limit {
		limit = want
	}
	var stalled atomic.Bool
	timer := time.AfterFunc(o.IdleTimeout, func() { stalled.Store(true); cancel() })
	defer timer.Stop()
	pw := &progressWriter{w: f, done: offset, total: total, fn: progress}
	if progress != nil {
		progress(offset, total)
	}
	_, err = io.Copy(pw, io.LimitReader(&idleReader{r: resp.Body, timer: timer, idle: o.IdleTimeout}, limit))
	cerr := f.Close()
	if err != nil {
		if stalled.Load() {
			return fmt.Errorf("no data received for %s", o.IdleTimeout)
		}
		return err
	}
	if cerr != nil {
		return cerr
	}
	if pw.done > o.MaxBytes {
		os.Remove(part)
		return PermanentError{fmt.Sprintf("download passed the %d byte limit", o.MaxBytes)}
	}
	if want >= 0 && pw.done-offset != want {
		return fmt.Errorf("download ended at %d of %d bytes", pw.done, offset+want)
	}
	if total >= 0 && pw.done < total {
		// A 206 that covered only part of the rest: ask for what follows.
		return errMore
	}
	return nil
}

// parseContentRange reads "bytes START-END/SIZE". size is -1 for "*".
func parseContentRange(v string) (start, end, size int64, ok bool) {
	rest, found := strings.CutPrefix(v, "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	span, sz, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	first, last, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, false
	}
	end, err = strconv.ParseInt(last, 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, false
	}
	if sz == "*" {
		return start, end, -1, true
	}
	size, err = strconv.ParseInt(sz, 10, 64)
	if err != nil || size <= 0 {
		return 0, 0, 0, false
	}
	return start, end, size, true
}

// idleReader pushes the stall deadline back every time bytes arrive, so only a
// connection that goes quiet is cut, never one that is merely slow.
type idleReader struct {
	r     io.Reader
	timer *time.Timer
	idle  time.Duration
}

func (i *idleReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.timer.Reset(i.idle)
	}
	return n, err
}

type progressWriter struct {
	w     io.Writer
	done  int64
	total int64
	fn    func(done, total int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if p.fn != nil && n > 0 {
		p.fn(p.done, p.total)
	}
	return n, err
}

// Lock takes an exclusive flock on lockPath so two downloads into the same part
// file never run at once. The kernel drops it when the holder exits, so a killed
// process never leaves it stuck. While another process holds it, wait as long as
// that process's part file keeps changing; give up after stall without a change.
func Lock(lockPath, part string, poll, stall time.Duration) (func(), error) {
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	lastSize, lastChange := int64(-1), time.Now()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", lockPath, err)
		}
		var size int64
		if st, serr := os.Stat(part); serr == nil {
			size = st.Size()
		}
		if size != lastSize {
			lastSize, lastChange = size, time.Now()
		} else if time.Since(lastChange) > stall {
			f.Close()
			return nil, fmt.Errorf("another download holds %s and its file %s has not moved for %s", lockPath, filepath.Base(part), stall)
		}
		time.Sleep(poll)
	}
}

// SHA256 is the hex sha256 of the file at path.
func SHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

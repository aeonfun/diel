package ledger

import (
	"os"
	"reflect"
	"testing"
	"time"
)

// settleCache waits out the cache's racy window, so the next listing keeps
// what it decodes.
func settleCache(t *testing.T) {
	t.Helper()
	time.Sleep(racyWindow + 100*time.Millisecond)
}

func TestListCachesDecodedRecordsAsCopies(t *testing.T) {
	s := New(t.TempDir())
	cost := Usage{CostUSD: 1}
	rec := &Record{ID: "run_a", Skill: "digest", Status: StatusCompleted, CreatedAt: time.Now(),
		AttemptLog: []Attempt{{Provider: "p", Usage: &cost}}, Approval: &Approval{State: ApprovalPending},
		Quota: &Quota{Providers: map[string]float64{"p": 10}}, ScopeViolations: []string{"x"}}
	if err := s.Save(rec); err != nil {
		t.Fatal(err)
	}
	settleCache(t)
	first, err := s.List()
	if err != nil || len(first) != 1 {
		t.Fatal(err, len(first))
	}
	// Cached now. Edit everything a caller could reach through the copy.
	first[0].Status = "edited"
	first[0].AttemptLog[0].Usage.CostUSD = 99
	first[0].Approval.State = ApprovalRejected
	first[0].Quota.Providers["p"] = 99
	first[0].ScopeViolations[0] = "edited"
	again, _ := New(s.Root).List()
	r := again[0]
	if r.Status != StatusCompleted || r.AttemptLog[0].Usage.CostUSD != 1 || r.Approval.State != ApprovalPending ||
		r.Quota.Providers["p"] != 10 || r.ScopeViolations[0] != "x" {
		t.Fatalf("an edit to a listed record leaked into the next listing: %+v", r)
	}
}

func TestListSeesRecordRewrittenInPlace(t *testing.T) {
	s := New(t.TempDir())
	if err := s.Save(&Record{ID: "run_a", Skill: "digest", Status: StatusRunning, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	settleCache(t)
	if _, err := s.List(); err != nil {
		t.Fatal(err)
	}
	// Same length, same modification time, same inode: only the change time
	// tells the cached copy is stale.
	path := s.Path("run_a")
	info, _ := os.Stat(path)
	raw, _ := os.ReadFile(path)
	edited := append([]byte(nil), raw...)
	copy(edited[bytesIndex(edited, "running"):], "partial")
	if err := os.WriteFile(path, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(path, info.ModTime(), info.ModTime())
	recs, _ := s.List()
	if recs[0].Status != "partial" {
		t.Fatalf("stale cached record: %s", recs[0].Status)
	}
}

func bytesIndex(b []byte, sub string) int {
	for i := 0; i+len(sub) <= len(b); i++ {
		if string(b[i:i+len(sub)]) == sub {
			return i
		}
	}
	panic("not found: " + sub)
}

// cloneRecord must deep-copy every pointer, slice and map a Record can hold,
// including fields added later: fill each one, then check no reference in the
// copy is shared with the original.
func TestCloneRecordSharesNothing(t *testing.T) {
	var r Record
	fill(reflect.ValueOf(&r).Elem(), 0)
	c := cloneRecord(&r)
	if !reflect.DeepEqual(&r, c) {
		t.Fatal("clone differs from the original")
	}
	checkNoAlias(t, "Record", reflect.ValueOf(r), reflect.ValueOf(*c))
}

func fill(v reflect.Value, depth int) {
	if depth > 4 {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.Type().Elem() == reflect.TypeOf(Record{}) {
			return // FollowUp.Child: in memory only, never decoded
		}
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), depth+1)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Unix(1, 0)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).CanSet() {
				fill(v.Field(i), depth+1)
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), depth+1)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k := reflect.New(v.Type().Key()).Elem()
		fill(k, depth+1)
		e := reflect.New(v.Type().Elem()).Elem()
		fill(e, depth+1)
		v.SetMapIndex(k, e)
	case reflect.String:
		v.SetString("s")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(1)
	case reflect.Uint8:
		v.SetUint(1)
	case reflect.Float64:
		v.SetFloat(1)
	}
}

func checkNoAlias(t *testing.T, path string, a, b reflect.Value) {
	t.Helper()
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() {
			return
		}
		if a.Pointer() == b.Pointer() {
			if a.Type().Elem() == reflect.TypeOf(Record{}) {
				return
			}
			t.Fatalf("%s is shared", path)
		}
		checkNoAlias(t, path, a.Elem(), b.Elem())
	case reflect.Slice:
		if a.Len() > 0 && a.Pointer() == b.Pointer() {
			t.Fatalf("%s is shared", path)
		}
		for i := 0; i < a.Len(); i++ {
			checkNoAlias(t, path+"[]", a.Index(i), b.Index(i))
		}
	case reflect.Map:
		if a.Len() > 0 && a.Pointer() == b.Pointer() {
			t.Fatalf("%s is shared", path)
		}
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			if a.Type().Field(i).IsExported() {
				checkNoAlias(t, path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i))
			}
		}
	}
}

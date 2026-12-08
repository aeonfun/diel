package ledger

import (
	"testing"
	"time"
)

// TestClaimSlotExclusive: the first claim of a key wins; a concurrent claim of
// the same key fails while it is held; after release the key can be claimed
// again. This is the compare-and-set guarantee that closes the resume race.
func TestClaimSlotExclusive(t *testing.T) {
	s := New(t.TempDir())
	now := time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)

	release, claimed, err := s.ClaimSlot("heartbeat|slot", now, time.Minute)
	if err != nil || !claimed {
		t.Fatalf("first claim should win: claimed=%v err=%v", claimed, err)
	}
	if _, ok, err := s.ClaimSlot("heartbeat|slot", now, time.Minute); err != nil || ok {
		t.Fatalf("second claim must fail while held: claimed=%v err=%v", ok, err)
	}
	// A different key is unaffected.
	if _, ok, _ := s.ClaimSlot("heartbeat|other", now, time.Minute); !ok {
		t.Fatal("a different key should claim independently")
	}
	release()
	if _, ok, _ := s.ClaimSlot("heartbeat|slot", now, time.Minute); !ok {
		t.Fatal("claim should succeed again after release")
	}
}

// TestClaimSlotStaleReclaim: a claim older than the ttl (a crashed holder) is
// reclaimed rather than wedging the slot forever.
func TestClaimSlotStaleReclaim(t *testing.T) {
	s := New(t.TempDir())
	t0 := time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC)
	if _, ok, _ := s.ClaimSlot("k", t0, time.Minute); !ok {
		t.Fatal("first claim should win")
	}
	// Ten minutes later the prior claim is stale and can be taken over.
	later := t0.Add(10 * time.Minute)
	if _, ok, err := s.ClaimSlot("k", later, time.Minute); err != nil || !ok {
		t.Fatalf("stale claim should be reclaimed: claimed=%v err=%v", ok, err)
	}
}

// TestClaimSlotEmptyKeyIsNoop: an empty key always "claims" so an unscheduled
// run is never blocked.
func TestClaimSlotEmptyKeyIsNoop(t *testing.T) {
	s := New(t.TempDir())
	if _, ok, err := s.ClaimSlot("", time.Now(), time.Minute); err != nil || !ok {
		t.Fatalf("empty key should be a no-op claim: claimed=%v err=%v", ok, err)
	}
}

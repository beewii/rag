package synchronization

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/beewii/rag/internal/core/sources/domain"
)

func TestBackoffDoublesFromOneMinuteUpToItsCap(t *testing.T) {
	for _, tc := range []struct {
		failures int
		want     time.Duration
	}{
		{0, time.Minute}, {1, time.Minute}, {2, 2 * time.Minute}, {3, 4 * time.Minute}, {9, 256 * time.Minute},
		{10, 6 * time.Hour}, {1000, 6 * time.Hour},
	} {
		if got := Backoff(tc.failures, 6*time.Hour, 0); got != tc.want {
			t.Errorf("Backoff(%d) = %v, want %v", tc.failures, got, tc.want)
		}
	}
	if got := Backoff(5, 3*time.Minute, 0); got != 3*time.Minute {
		t.Errorf("Backoff under a small cap = %v", got)
	}
}

func TestBackoffJitterStaysBelowTheDelay(t *testing.T) {
	for _, jitter := range []float64{-1, 0, 0.5, 0.999, 2} {
		got := Backoff(3, time.Hour, jitter)
		if got > 4*time.Minute || got < 4*time.Minute*4/5 {
			t.Errorf("Backoff with jitter %v = %v, want within [3m12s, 4m]", jitter, got)
		}
	}
	if got := Backoff(100, time.Hour, 0.999); got > time.Hour {
		t.Errorf("jitter exceeded the cap: %v", got)
	}
}

type classified struct{ outcome domain.TestOutcome }

func (c classified) Error() string               { return "provider said something private" }
func (c classified) Outcome() domain.TestOutcome { return c.outcome }

func TestReasonOfClassifiesWithoutTheMessage(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want Reason
	}{
		{classified{domain.TestUnreachable}, ReasonUnreachable},
		{fmt.Errorf("wrapped: %w", classified{domain.TestAddressRefused}), ReasonAddressRefused},
		{classified{domain.TestCredentialRefused}, ReasonCredentialRefused},
		{classified{domain.TestPermissionMissing}, ReasonPermissionMissing},
		{classified{domain.TestLocationMissing}, ReasonLocationMissing},
		{classified{domain.TestFailed}, ReasonFailed},
		{classified{domain.TestSucceeded}, ReasonFailed},
		{fmt.Errorf("load: %w", domain.ErrCredentialMissing), ReasonCredentialMissing},
		{domain.ErrCredentialUnavailable, ReasonCredentialUnavailable},
		{domain.ErrCredentialUnreadable, ReasonCredentialUnavailable},
		{errors.New("anything else"), ReasonFailed},
		{domain.ErrProviderUnavailable, ReasonFailed},
	} {
		if got := ReasonOf(tc.err); got != tc.want {
			t.Errorf("ReasonOf(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	if len(Reasons()) != 8 {
		t.Fatalf("Reasons() = %v", Reasons())
	}
}

func TestCountersAdd(t *testing.T) {
	got := Counters{Seen: 1, New: 2, Changed: 3, Unchanged: 4, NewlyMissed: 5, Removed: 6}.Add(Counters{Seen: 10, New: 20, Changed: 30, Unchanged: 40, NewlyMissed: 50, Removed: 60})
	if got != (Counters{Seen: 11, New: 22, Changed: 33, Unchanged: 44, NewlyMissed: 55, Removed: 66}) {
		t.Fatalf("Add = %+v", got)
	}
}

package llmfail

import (
	"strings"
	"sync"
	"testing"
)

func TestClassifyMatchesAuthBeforeQuotaBeforeRateBeforeTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		text string
		want Failure
	}{
		{"auth code", "API error (401): unauthorized", Auth},
		{"auth beats rate", "unauthorized, then 429 too many requests", Auth},
		{"quota beats rate", "API error (402): insufficient_quota; also rate limit", Quota},
		{"rate beats timeout", "API error (429) rate limit after request timeout", Rate},
		{"rate overload", "overloaded_error from upstream", Rate},
		{"timeout code", "API error (408): request timeout", Timeout},
		{"timeout deadline", "context deadline exceeded while waiting for the gateway", Timeout},
		{"quota chinese", "网关返回：余额不足，请充值", Quota},
		{"quota arrears", "账户欠费，调用被拒绝", Quota},
		{"auth invalid key", "Invalid API key provided", Auth},
		{"auth case-insensitive", "UNAUTHORIZED", Auth},
		{"transient fallback", "API error (500): internal server error", Transient},
		{"empty text", "", None},
		{"blank text", "   \n\t", None},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.text); got != tc.want {
				t.Fatalf("Classify(%q) = %s, want %s", tc.text, got, tc.want)
			}
		})
	}
}

func TestFailureStringIsTheReasonCode(t *testing.T) {
	for _, tc := range []struct {
		f    Failure
		want string
	}{
		{None, "none"},
		{Auth, "auth"},
		{Quota, "quota"},
		{Rate, "rate"},
		{Timeout, "timeout"},
		{Transient, "transient"},
	} {
		if got := tc.f.String(); got != tc.want {
			t.Fatalf("Failure(%d).String() = %q, want %q", tc.f, got, tc.want)
		}
	}
}

func TestPausesOnlyAuthQuotaAndTimeout(t *testing.T) {
	for _, f := range []Failure{None, Auth, Quota, Rate, Timeout, Transient} {
		want := f == Auth || f == Quota || f == Timeout
		if got := f.Pauses(); got != want {
			t.Fatalf("%s.Pauses() = %v, want %v", f, got, want)
		}
	}
}

func TestDedupeAnnouncesOnlyFirstOfConsecutiveSameClass(t *testing.T) {
	d := NewDedupe()
	if !d.ShouldAnnounce(Auth) {
		t.Fatal("first auth failure did not announce")
	}
	if d.ShouldAnnounce(Auth) {
		t.Fatal("second consecutive auth failure announced again")
	}
	if d.ShouldAnnounce(Auth) {
		t.Fatal("third consecutive auth failure announced again")
	}
}

func TestDedupeAnnouncesAgainAfterInterleavedClass(t *testing.T) {
	d := NewDedupe()
	if !d.ShouldAnnounce(Auth) || d.ShouldAnnounce(Auth) {
		t.Fatal("auth streak did not dedupe")
	}
	if d.ShouldAnnounce(Transient) {
		t.Fatal("transient failure must never announce")
	}
	if !d.ShouldAnnounce(Auth) {
		t.Fatal("auth after an interleaved transient is no longer consecutive and must announce")
	}
}

func TestDedupeNoneLeavesStateUntouched(t *testing.T) {
	d := NewDedupe()
	if !d.ShouldAnnounce(Auth) {
		t.Fatal("first auth failure did not announce")
	}
	if d.ShouldAnnounce(None) {
		t.Fatal("None must never announce")
	}
	if d.ShouldAnnounce(Auth) {
		t.Fatal("None silently cleared the dedupe state")
	}
}

func TestDedupeResetReopensAnnouncement(t *testing.T) {
	d := NewDedupe()
	if !d.ShouldAnnounce(Quota) || d.ShouldAnnounce(Quota) {
		t.Fatal("quota streak did not dedupe")
	}
	d.Reset()
	if !d.ShouldAnnounce(Quota) {
		t.Fatal("quota after Reset did not announce")
	}
}

func TestDedupeConcurrentSameClassAnnouncesExactlyOnce(t *testing.T) {
	d := NewDedupe()
	const workers = 64
	var announced sync.WaitGroup
	announced.Add(workers)
	var mu sync.Mutex
	count := 0
	var start sync.WaitGroup
	start.Add(workers)
	for range workers {
		go func() {
			start.Done()
			start.Wait()
			if d.ShouldAnnounce(Timeout) {
				mu.Lock()
				count++
				mu.Unlock()
			}
			announced.Done()
		}()
	}
	announced.Wait()
	if count != 1 {
		t.Fatalf("consecutive timeout failures announced %d times, want exactly 1", count)
	}
}

func TestClassifyNeverPanicsOnLongText(t *testing.T) {
	text := strings.Repeat("api error (429) ", 10000)
	if got := Classify(text); got != Rate {
		t.Fatalf("Classify(long text) = %s, want rate", got)
	}
}

// ByName is the string→class lookup callers across a process boundary use:
// every declared class round-trips through String, and an unknown name is a
// miss rather than a silent None.
func TestByNameRoundTripsEveryClass(t *testing.T) {
	for _, f := range []Failure{None, Auth, Quota, Rate, Timeout, Transient} {
		got, ok := ByName(f.String())
		if !ok || got != f {
			t.Errorf("ByName(%q) = %v, %v; want %v, true", f.String(), got, ok, f)
		}
	}
	if _, ok := ByName("connection"); ok {
		t.Fatal("ByName accepted an undeclared name")
	}
	if _, ok := ByName(""); ok {
		t.Fatal("ByName accepted an empty name")
	}
}

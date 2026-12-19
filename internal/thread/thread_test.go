package thread

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// msg builds a prepared message. minute orders messages in time; headers are
// "Name: value" pairs.
func msg(id string, minute int, subject, from string, to []string, headers ...string) *model.Message {
	m := &model.Message{
		ID:      id,
		Subject: subject,
		Sender:  model.Address{Address: from},
		Time:    t0.Add(time.Duration(minute) * time.Minute),
	}
	for _, a := range to {
		m.To = append(m.To, model.Address{Address: a})
	}
	if len(headers) > 0 {
		m.RawHeaders = strings.Join(headers, "\r\n") + "\r\n"
	}
	m.Prepare()
	return m
}

func ids(t *model.Thread) []string {
	out := make([]string, len(t.Messages))
	for i, m := range t.Messages {
		out[i] = m.ID
	}
	return out
}

func threadOf(t *testing.T, threads []*model.Thread, msgID string) *model.Thread {
	t.Helper()
	for _, th := range threads {
		for _, m := range th.Messages {
			if m.ID == msgID {
				return th
			}
		}
	}
	t.Fatalf("message %s is in no thread", msgID)
	return nil
}

func TestReplyChain(t *testing.T) {
	a := msg("A", 0, "Quote", "alice@example.com", []string{"me@example.org"},
		"Message-Id: <a@example.com>", "References: <A@protonmail.internalid>")
	b := msg("B", 10, "Re: Quote", "me@example.org", []string{"alice@example.com"},
		"Message-Id: <b@example.org>", "In-Reply-To: <a@example.com>",
		"References: <a@example.com> <B@protonmail.internalid>")
	c := msg("C", 20, "Re: Quote", "alice@example.com", []string{"me@example.org"},
		"Message-Id: <c@example.com>", "In-Reply-To: <b@example.org>",
		"References: <a@example.com>\r\n <b@example.org> <C@protonmail.internalid>")
	other := msg("X", 5, "Unrelated", "bob@example.net", []string{"me@example.org"},
		"Message-Id: <x@example.net>")

	threads := Build([]*model.Message{c, other, a, b})
	if len(threads) != 2 {
		t.Fatalf("got %d threads, want 2", len(threads))
	}
	// Ordered by Last() descending: the chain ends at minute 20.
	if got := ids(threads[0]); !reflect.DeepEqual(got, []string{"A", "B", "C"}) {
		t.Errorf("chain = %v", got)
	}
	if got := ids(threads[1]); !reflect.DeepEqual(got, []string{"X"}) {
		t.Errorf("other = %v", got)
	}
	for _, m := range []*model.Message{a, b, c} {
		if m.ThreadID != threads[0].ID {
			t.Errorf("%s ThreadID = %q, want %q", m.ID, m.ThreadID, threads[0].ID)
		}
	}
	if other.ThreadID != threads[1].ID || other.ThreadID == a.ThreadID {
		t.Errorf("other ThreadID = %q", other.ThreadID)
	}
	if len(threads[0].Related) != 0 || len(threads[1].Related) != 0 {
		t.Errorf("unexpected Related: %v %v", threads[0].Related, threads[1].Related)
	}
}

func TestBranch(t *testing.T) {
	p := msg("P", 0, "Plan", "a@example.com", nil, "Message-Id: <p@example.com>")
	r1 := msg("R1", 1, "Re: Plan", "b@example.com", nil, "Message-Id: <r1@example.com>", "In-Reply-To: <p@example.com>")
	r2 := msg("R2", 2, "Re: Plan", "c@example.com", nil, "Message-Id: <r2@example.com>", "In-Reply-To: <p@example.com>")
	threads := Build([]*model.Message{r2, r1, p})
	if len(threads) != 1 || !reflect.DeepEqual(ids(threads[0]), []string{"P", "R1", "R2"}) {
		t.Fatalf("threads = %v", threads)
	}
}

func TestAbsentParentSharedReference(t *testing.T) {
	// The parent <gone@example.com> was never exported; the two replies only
	// meet through that shared References entry.
	r1 := msg("R1", 1, "Re: Lost", "b@example.com", nil,
		"Message-Id: <r1@example.com>", "References: <gone@example.com> <R1@protonmail.internalid>")
	r2 := msg("R2", 2, "Re: Lost", "c@example.com", nil,
		"Message-Id: <r2@example.com>", "References: <root@example.com> <gone@example.com>")
	threads := Build([]*model.Message{r1, r2})
	if len(threads) != 1 || len(threads[0].Messages) != 2 {
		t.Fatalf("want one thread of two, got %d threads", len(threads))
	}
}

func TestIdentityViaExternalIDAndInternalID(t *testing.T) {
	// No Message-Id header in the metadata: replies still find the parent
	// through ExternalID or the synthesised internal ID.
	a := msg("A=", 0, "One", "a@example.com", nil)
	a.ExternalID = "ext-a@mail.example.com"
	b := msg("B=", 1, "Re: One", "b@example.com", nil, "In-Reply-To: <ext-a@mail.example.com>")
	c := msg("C=", 2, "Re: One", "a@example.com", nil, "In-Reply-To:   <B=@protonmail.internalid>  ")
	d := msg("D=", 3, "Re: One", "a@example.com", nil, "In-Reply-To: <EXT-A@mail.example.com>") // case differs
	threads := Build([]*model.Message{a, b, c, d})
	if len(threads) != 2 {
		t.Fatalf("got %d threads, want 2", len(threads))
	}
	if got := ids(threadOf(t, threads, "A=")); !reflect.DeepEqual(got, []string{"A=", "B=", "C="}) {
		t.Errorf("thread = %v", got)
	}
}

func TestNoHeadersSingletons(t *testing.T) {
	a := msg("A", 0, "", "", nil)
	b := msg("B", 1, "", "", nil)
	c := &model.Message{ID: "C", Time: t0.Add(2 * time.Minute)} // not even Prepare()d
	threads := Build([]*model.Message{a, nil, b, c})
	if len(threads) != 3 {
		t.Fatalf("got %d threads, want 3", len(threads))
	}
	for _, th := range threads {
		if len(th.Messages) != 1 || len(th.Related) != 0 {
			t.Errorf("thread %s: %v related %v", th.ID, ids(th), th.Related)
		}
	}
	if Build(nil) != nil {
		t.Error("Build(nil) should be empty")
	}
}

func TestSameSubjectNoHeadersIsRelatedNotMerged(t *testing.T) {
	a := msg("A", 0, "Invoice 2026-11", "alice@example.com", []string{"me@example.org"}, "Message-Id: <a@example.com>")
	b := msg("B", 10, "RE: Invoice 2026-11", "ME@example.org", []string{"alice@example.com"})
	// Same subject, no participant in common: not related.
	c := msg("C", 20, "Invoice 2026-11", "carol@example.net", []string{"dave@example.net"})
	// Overlapping participants but a too-short base subject.
	d := msg("D", 30, "Re: hi", "alice@example.com", []string{"me@example.org"})
	e := msg("E", 40, "hi", "alice@example.com", []string{"me@example.org"})

	threads := Build([]*model.Message{a, b, c, d, e})
	if len(threads) != 5 {
		t.Fatalf("got %d threads, want 5", len(threads))
	}
	ta, tb := threadOf(t, threads, "A"), threadOf(t, threads, "B")
	if !reflect.DeepEqual(ta.Related, []string{tb.ID}) || !reflect.DeepEqual(tb.Related, []string{ta.ID}) {
		t.Errorf("Related: A=%v B=%v (ids %s %s)", ta.Related, tb.Related, ta.ID, tb.ID)
	}
	for _, id := range []string{"C", "D", "E"} {
		if r := threadOf(t, threads, id).Related; len(r) != 0 {
			t.Errorf("%s Related = %v, want none", id, r)
		}
	}
}

func TestGarbageHeaders(t *testing.T) {
	// Self-reference, empty IDs and junk must neither panic nor glue
	// unrelated messages together.
	a := msg("A", 0, "a", "a@example.com", nil,
		"Message-Id: <a@example.com>", "In-Reply-To: <a@example.com>",
		"References: <> < > <a@example.com> not-an-id (comment) <two words> <unterminated")
	b := msg("B", 1, "b", "b@example.com", nil,
		"Message-Id: <>", "In-Reply-To: ", "References: <> < > not-an-id <two words>")
	c := msg("C", 2, "c", "c@example.com", nil,
		"Message-Id: ", "References: junk <<c-parent@example.com>> <unterminated")
	d := msg("D", 3, "d", "d@example.com", nil, "Message-Id: bare-d@example.com")
	e := msg("E", 4, "e", "e@example.com", nil, "In-Reply-To: bare-d@example.com", "References: bare-d@example.com")
	f := msg("", 5, "f", "f@example.com", nil)
	g := msg("", 6, "g", "g@example.com", nil)

	threads := Build([]*model.Message{a, b, c, d, e, f, g})
	if len(threads) != 6 {
		for _, th := range threads {
			t.Logf("%s %v", th.ID, ids(th))
		}
		t.Fatalf("got %d threads, want 6", len(threads))
	}
	if got := ids(threadOf(t, threads, "D")); !reflect.DeepEqual(got, []string{"D", "E"}) {
		t.Errorf("bare-ID thread = %v", got)
	}
}

func TestExtractIDs(t *testing.T) {
	cases := []struct {
		in   string
		bare bool
		want []string
	}{
		{"<a@x> <b@x>", false, []string{"a@x", "b@x"}},
		{"<a@x>,<b@x>\t< c@x >", false, []string{"a@x", "b@x", "c@x"}},
		{"junk <a@x> more junk", true, []string{"a@x"}},
		{"<junk <a@x>", false, []string{"a@x"}},
		{"a@x", true, []string{"a@x"}},
		{"a@x", false, nil},
		{"no id here", true, nil},
		{"<>", true, nil},
		{"", true, nil},
	}
	for _, c := range cases {
		if got := extractIDs(c.in, c.bare); !reflect.DeepEqual(got, c.want) {
			t.Errorf("extractIDs(%q, %v) = %v, want %v", c.in, c.bare, got, c.want)
		}
	}
}

func TestBaseSubject(t *testing.T) {
	cases := map[string]string{
		"Hello World":                "hello world",
		"Re: Hello":                  "hello",
		"RE: Hello":                  "hello",
		"re:Hello":                   "hello",
		"Fwd: Hello":                 "hello",
		"FW: Hello":                  "hello",
		"Fw: Hello":                  "hello",
		"回覆: 報價單":                    "報價單",
		"轉寄: 報價單":                    "報價單",
		"答复: 报价单":                    "报价单",
		"转发: 报价单":                    "报价单",
		"回覆：報價單":                     "報價單",
		"Re： Hello":                  "hello",
		"Re[2]: Hello":               "hello",
		"Re(3): Hello":               "hello",
		"RE: Fwd: 回覆: FW: Re: Hello": "hello",
		"  Re:   Hello   there  ":    "hello there",
		"AW: WG: Angebot":            "angebot",
		"Re : Hello":                 "hello",
		"Report: Q3":                 "report: q3",
		"Regarding: x":               "regarding: x",
		"Trip: Paris":                "trip: paris",
		"Re[x]: Hello":               "re[x]: hello",
		"Re:":                        "",
		"":                           "",
		"Hello Re: World":            "hello re: world",
	}
	for in, want := range cases {
		if got := BaseSubject(in); got != want {
			t.Errorf("BaseSubject(%q) = %q, want %q", in, got, want)
		}
	}
}

// corpus builds n messages in chains of chainLen, with a few recurring
// subjects so Related has work to do.
func corpus(n, chainLen int) []*model.Message {
	msgs := make([]*model.Message, 0, n)
	for i := 0; i < n; i++ {
		chain, pos := i/chainLen, i%chainLen
		id := fmt.Sprintf("m%d", i)
		headers := []string{fmt.Sprintf("Message-Id: <%d.%d@example.com>", chain, pos)}
		var refs []string
		for p := 0; p < pos; p++ {
			refs = append(refs, fmt.Sprintf("<%d.%d@example.com>", chain, p))
		}
		refs = append(refs, "<"+id+"@protonmail.internalid>")
		headers = append(headers, "References: "+strings.Join(refs, " "))
		if pos > 0 {
			headers = append(headers, fmt.Sprintf("In-Reply-To: <%d.%d@example.com>", chain, pos-1))
		}
		subject := fmt.Sprintf("Topic %d", chain%500)
		if pos > 0 {
			subject = "Re: " + subject
		}
		msgs = append(msgs, msg(id, i, subject, fmt.Sprintf("user%d@example.com", chain%50),
			[]string{"me@example.org"}, headers...))
	}
	return msgs
}

type snapshot struct {
	ID      string
	Msgs    []string
	Related []string
}

func snap(threads []*model.Thread) []snapshot {
	out := make([]snapshot, len(threads))
	for i, th := range threads {
		out[i] = snapshot{th.ID, ids(th), th.Related}
	}
	return out
}

func TestOrderIndependenceAndStableID(t *testing.T) {
	msgs := corpus(600, 3)
	// Identical timestamps exercise the tie-breaks.
	for i := 0; i < 30; i++ {
		msgs[i].Time = t0
	}
	want := snap(Build(msgs))
	wantThreadID := map[string]string{}
	for _, m := range msgs {
		wantThreadID[m.ID] = m.ThreadID
	}

	rng := rand.New(rand.NewSource(1))
	for round := 0; round < 5; round++ {
		shuffled := append([]*model.Message(nil), msgs...)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		got := snap(Build(shuffled))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: result depends on input order", round)
		}
		for _, m := range msgs {
			if m.ThreadID != wantThreadID[m.ID] {
				t.Fatalf("round %d: %s ThreadID changed", round, m.ID)
			}
		}
	}

	// sha1("m0")[:10], fixed so a change in the ID scheme is noticed: other
	// packages put this ID in export folder names.
	if got, want := threadOf(t, Build(msgs), "m0").ID, "dd43186d84"; got != want {
		t.Errorf("thread ID of m0 = %q, want %q", got, want)
	}
}

func TestThreadIDIsSHA1OfEarliest(t *testing.T) {
	a := msg("abc", 5, "s", "a@example.com", nil, "Message-Id: <1@example.com>")
	b := msg("zzz", 0, "s", "a@example.com", nil, "Message-Id: <2@example.com>", "In-Reply-To: <1@example.com>")
	threads := Build([]*model.Message{a, b})
	// sha1("zzz") = 40fa37ec00c761c7dbb6ebdee6d4a260b922f5f4
	if len(threads) != 1 || threads[0].ID != "40fa37ec00" {
		t.Fatalf("ID = %q, want 40fa37ec00", threads[0].ID)
	}
}

func TestRelatedIsSymmetricInLargeBucket(t *testing.T) {
	// One recurring subject, one common participant: a clique far larger
	// than the window. Related must stay bounded and symmetric.
	var msgs []*model.Message
	for i := 0; i < 1000; i++ {
		msgs = append(msgs, msg(fmt.Sprintf("r%d", i), i, "Your receipt", "shop@example.com", []string{"me@example.org"}))
	}
	threads := Build(msgs)
	byID := map[string]*model.Thread{}
	for _, th := range threads {
		byID[th.ID] = th
	}
	for _, th := range threads {
		if n := len(th.Related); n == 0 || n > 2*relatedWindow {
			t.Fatalf("thread %s has %d related", th.ID, n)
		}
		for _, r := range th.Related {
			found := false
			for _, back := range byID[r].Related {
				if back == th.ID {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s lists %s but not the reverse", th.ID, r)
			}
		}
	}
}

func TestFiftyThousandIsFast(t *testing.T) {
	msgs := corpus(50000, 4)
	start := time.Now()
	threads := Build(msgs)
	elapsed := time.Since(start)
	if len(threads) != 12500 {
		t.Fatalf("got %d threads, want 12500", len(threads))
	}
	t.Logf("50,000 messages threaded in %v", elapsed)
	// Generous bound (race detector, slow CI); the point is to catch an
	// accidental quadratic, which would take minutes.
	if elapsed > 5*time.Second {
		t.Errorf("Build took %v", elapsed)
	}
}

func BenchmarkBuild50k(b *testing.B) {
	msgs := corpus(50000, 4)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Build(msgs)
	}
}

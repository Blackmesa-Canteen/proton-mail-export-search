package thread

import (
	"testing"
	"time"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

func relMsg(id, from, to, subject string, sent bool, day int) *model.Message {
	m := &model.Message{
		ID:      id,
		Subject: subject,
		Sender:  model.Address{Address: from},
		To:      []model.Address{{Address: to}},
		Time:    time.Date(2026, 3, day, 9, 0, 0, 0, time.UTC),
	}
	if sent {
		m.Flags = 1 << 1
	} else {
		m.Flags = 1 << 0
	}
	m.Prepare()
	return m
}

// The account owner is in every conversation, so they must not be what makes
// two same-subject threads related.
func TestRelatedIgnoresOwnAddress(t *testing.T) {
	const me = "me@example.com"
	msgs := []*model.Message{
		relMsg("a", me, "alice@example.com", "Invoice for March", true, 1),
		relMsg("b", me, "bob@example.org", "Invoice for March", true, 2),
		relMsg("c", "alice@example.com", me, "Re: Invoice for March", false, 3),
	}
	threads := Build(msgs)
	if len(threads) != 3 {
		t.Fatalf("got %d threads, want 3", len(threads))
	}
	related := map[string][]string{}
	byMsg := map[string]*model.Thread{}
	for _, th := range threads {
		byMsg[th.Messages[0].ID] = th
		related[th.Messages[0].ID] = th.Related
	}
	if len(related["b"]) != 0 {
		t.Errorf("thread with bob shares only the owner's address, want no related threads, got %v", related["b"])
	}
	if len(related["a"]) != 1 || related["a"][0] != byMsg["c"].ID {
		t.Errorf("alice threads should be related to each other, got %v", related["a"])
	}
}

// A note to self has no other participant; it should still relate to another
// note with the same subject.
func TestRelatedSelfOnlyThreads(t *testing.T) {
	const me = "me@example.com"
	threads := Build([]*model.Message{
		relMsg("a", me, me, "Shopping list", true, 1),
		relMsg("b", me, me, "Shopping list", true, 2),
	})
	for _, th := range threads {
		if len(th.Related) != 1 {
			t.Errorf("thread %s: related = %v, want the other note", th.ID, th.Related)
		}
	}
}

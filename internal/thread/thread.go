// Package thread rebuilds conversations. The Proton export carries no
// conversation ID, so messages are grouped by the Message-Id / In-Reply-To /
// References graph instead.
package thread

import (
	"crypto/sha1"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

// internalIDSuffix is what Proton Bridge appends to a message ID when it
// synthesises a Message-Id or a trailing References entry.
const internalIDSuffix = "@protonmail.internalid"

// minBaseSubjectLen keeps subjects like "hi" or "ok" from relating half the
// mailbox to itself. Measured in bytes, so a two-character CJK subject (six
// bytes) still qualifies: it carries about as much as a short English word.
const minBaseSubjectLen = 4

// relatedWindow bounds how far, in time-ordered positions inside one
// base-subject bucket, we look for related threads. Without a bound, a
// recurring subject ("Your receipt") with the account owner as a common
// participant forms a clique whose Related lists are quadratic in total.
// Buckets no larger than relatedWindow+1 are still compared exhaustively.
const relatedWindow = 64

// Build groups msgs into threads, sets m.ThreadID on every message and returns
// the threads ordered by Last() descending. The result does not depend on the
// order of msgs.
func Build(msgs []*model.Message) []*model.Thread {
	sorted := make([]*model.Message, 0, len(msgs))
	for _, m := range msgs {
		if m != nil {
			sorted = append(sorted, m)
		}
	}
	// A total order up front is what makes everything below independent of
	// input order: thread membership order, earliest message, and ties.
	sort.SliceStable(sorted, func(i, j int) bool { return messageLess(sorted[i], sorted[j]) })

	uf := newUnionFind(len(sorted))
	idNode := make(map[string]int, len(sorted)*2)
	link := func(msg int, id string) {
		if id == "" {
			return
		}
		n, ok := idNode[id]
		if !ok {
			n = uf.add()
			idNode[id] = n
		}
		uf.union(msg, n)
	}

	for i, m := range sorted {
		if m.ID != "" {
			link(i, m.ID+internalIDSuffix)
		}
		link(i, cleanID(m.ExternalID))
		for _, v := range m.HeaderValues("Message-Id") {
			for _, id := range extractIDs(v, true) {
				link(i, id)
			}
		}
		for _, v := range m.HeaderValues("In-Reply-To") {
			for _, id := range extractIDs(v, true) {
				link(i, id)
			}
		}
		// References is a list, so unlike the two headers above a value
		// without angle brackets is more likely junk than a bare ID.
		for _, v := range m.HeaderValues("References") {
			for _, id := range extractIDs(v, false) {
				link(i, id)
			}
		}
	}

	byRoot := make(map[int]*model.Thread)
	var threads []*model.Thread
	for i, m := range sorted {
		r := uf.find(i)
		t := byRoot[r]
		if t == nil {
			t = &model.Thread{ID: threadID(m.ID)}
			byRoot[r] = t
			threads = append(threads, t)
		}
		t.Messages = append(t.Messages, m)
		m.ThreadID = t.ID
	}

	sort.SliceStable(threads, func(i, j int) bool {
		a, b := threads[i], threads[j]
		if !a.Last().Equal(b.Last()) {
			return a.Last().After(b.Last())
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return messageLess(a.Messages[0], b.Messages[0])
	})

	setRelated(threads, ownAddresses(sorted))
	return threads
}

// ownAddresses returns the addresses the account sends from. The account
// owner takes part in every conversation, so counting them as a shared
// participant would make any two threads with the same subject look related.
func ownAddresses(msgs []*model.Message) map[string]bool {
	own := map[string]bool{}
	for _, m := range msgs {
		if m.IsSent() && m.Sender.Address != "" {
			own[strings.ToLower(m.Sender.Address)] = true
		}
	}
	return own
}

// otherParticipants is Thread.Participants without the account's own
// addresses. A thread the owner wrote to themselves keeps its participants,
// otherwise it could never relate to anything.
func otherParticipants(t *model.Thread, own map[string]bool) []string {
	all := t.Participants()
	others := make([]string, 0, len(all))
	for _, a := range all {
		if !own[a] {
			others = append(others, a)
		}
	}
	if len(others) == 0 {
		return all
	}
	return others
}

func messageLess(a, b *model.Message) bool {
	if !a.Time.Equal(b.Time) {
		return a.Time.Before(b.Time)
	}
	if a.ID != b.ID {
		return a.ID < b.ID
	}
	// Same ID twice only happens when the caller skipped de-duplication;
	// fall back to something on-disk so the order is still total.
	return a.MetadataPath+"\x00"+a.EMLPath < b.MetadataPath+"\x00"+b.EMLPath
}

func threadID(earliestMessageID string) string {
	sum := sha1.Sum([]byte(earliestMessageID))
	return hex.EncodeToString(sum[:])[:10]
}

// setRelated fills Thread.Related. threads must already be in final order.
func setRelated(threads []*model.Thread, own map[string]bool) {
	participants := make([][]string, len(threads))
	buckets := make(map[string][]int)
	for i, t := range threads {
		seen := map[string]bool{}
		for _, m := range t.Messages {
			bs := BaseSubject(m.Subject)
			if len(bs) < minBaseSubjectLen || seen[bs] {
				continue
			}
			seen[bs] = true
			buckets[bs] = append(buckets[bs], i)
		}
	}

	related := make([]map[int]bool, len(threads))
	for _, bucket := range buckets {
		if len(bucket) < 2 {
			continue
		}
		// bucket is ascending by thread index, i.e. ordered by Last(), so
		// positional distance approximates distance in time.
		for _, i := range bucket {
			if participants[i] == nil {
				participants[i] = otherParticipants(threads[i], own)
			}
		}
		for a := 0; a < len(bucket); a++ {
			end := min(a+relatedWindow, len(bucket)-1)
			for b := a + 1; b <= end; b++ {
				i, j := bucket[a], bucket[b]
				if !sortedIntersect(participants[i], participants[j]) {
					continue
				}
				if related[i] == nil {
					related[i] = map[int]bool{}
				}
				if related[j] == nil {
					related[j] = map[int]bool{}
				}
				related[i][j] = true
				related[j][i] = true
			}
		}
	}

	for i, set := range related {
		if len(set) == 0 {
			continue
		}
		ids := make([]string, 0, len(set))
		for j := range set {
			ids = append(ids, threads[j].ID)
		}
		sort.Strings(ids)
		threads[i].Related = ids
	}
}

func sortedIntersect(a, b []string) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			return true
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return false
}

// cleanID trims whitespace and one layer of angle brackets, and rejects
// anything that cannot be a message ID. IDs are compared case-sensitively.
func cleanID(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "<")
	s = strings.TrimSuffix(s, ">")
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, " \t\r\n<>") {
		return ""
	}
	return s
}

// extractIDs returns every <...> token in a header value. When there are no
// brackets at all and allowBare is set, the whole value is accepted if it
// looks like a single ID (some senders omit the brackets).
func extractIDs(v string, allowBare bool) []string {
	var out []string
	rest := v
	found := false
	for {
		open := strings.IndexByte(rest, '<')
		if open < 0 {
			break
		}
		rest = rest[open+1:]
		end := strings.IndexAny(rest, "<>")
		if end < 0 {
			break
		}
		if rest[end] == '<' {
			// "<junk <real@id>": restart at the inner bracket.
			rest = rest[end:]
			continue
		}
		found = true
		if id := cleanID(rest[:end]); id != "" {
			out = append(out, id)
		}
		rest = rest[end+1:]
	}
	if !found && allowBare && strings.Contains(v, "@") {
		if id := cleanID(v); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// replyPrefixes are the reply/forward markers mail clients put in front of a
// subject, already folded.
var replyPrefixes = []string{
	"re", "fw", "fwd", "aw", "wg", "sv", "tr", "antw",
	"回覆", "回复", "答复", "答覆", "轉寄", "转发", "轉發", "转寄",
}

// BaseSubject strips reply and forward prefixes (stacked, counted like
// "Re[2]:", with an ASCII or full-width colon) and folds the remainder.
func BaseSubject(s string) string {
	s = strings.Join(strings.Fields(model.Fold(s)), " ")
	for {
		rest, ok := stripPrefix(s)
		if !ok {
			return s
		}
		s = rest
	}
}

func stripPrefix(s string) (string, bool) {
	for _, p := range replyPrefixes {
		if !strings.HasPrefix(s, p) {
			continue
		}
		rest := s[len(p):]
		rest = stripCounter(rest)
		rest = strings.TrimLeft(rest, " ")
		switch {
		case strings.HasPrefix(rest, ":"):
			rest = rest[1:]
		case strings.HasPrefix(rest, "："):
			rest = rest[len("："):]
		default:
			continue
		}
		return strings.TrimLeft(rest, " "), true
	}
	return s, false
}

// stripCounter removes a reply counter such as "[2]" or "(3)".
func stripCounter(s string) string {
	if s == "" {
		return s
	}
	var closer byte
	switch s[0] {
	case '[':
		closer = ']'
	case '(':
		closer = ')'
	default:
		return s
	}
	i := 1
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 1 || i >= len(s) || s[i] != closer {
		return s
	}
	return s[i+1:]
}

type unionFind struct {
	parent []int32
	size   []int32
}

func newUnionFind(n int) *unionFind {
	u := &unionFind{parent: make([]int32, n, n*3), size: make([]int32, n, n*3)}
	for i := range u.parent {
		u.parent[i] = int32(i)
		u.size[i] = 1
	}
	return u
}

func (u *unionFind) add() int {
	n := len(u.parent)
	u.parent = append(u.parent, int32(n))
	u.size = append(u.size, 1)
	return n
}

func (u *unionFind) find(x int) int {
	root := x
	for int(u.parent[root]) != root {
		root = int(u.parent[root])
	}
	for int(u.parent[x]) != root {
		next := int(u.parent[x])
		u.parent[x] = int32(root)
		x = next
	}
	return root
}

func (u *unionFind) union(a, b int) {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return
	}
	if u.size[ra] < u.size[rb] {
		ra, rb = rb, ra
	}
	u.parent[rb] = int32(ra)
	u.size[ra] += u.size[rb]
}

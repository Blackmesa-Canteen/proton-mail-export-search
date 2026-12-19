package output

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Blackmesa-Canteen/proton-mail-export-search/internal/model"
)

const (
	// maxNameBytes is the limit for any single file or directory name we
	// create. Most filesystems allow 255 bytes; 200 leaves room for tools
	// that append their own suffixes.
	maxNameBytes = 200

	metadataExt     = ".metadata.json"
	unassembledMark = "_UNASSEMBLED"

	// maxBaseBytes bounds the shared stem of a message's files so that the
	// longest decoration (the metadata extension) still fits.
	maxBaseBytes = maxNameBytes - len(metadataExt)

	maxSenderBytes        = 64
	maxThreadSubjectBytes = 100
	// Room for the "_2", "_3"… suffix added when a directory already exists.
	maxThreadDirBytes = maxNameBytes - 10

	noSubject     = "no_subject"
	unknownSender = "unknown_sender"
)

// SanitizeName turns arbitrary text into a single safe path component: the
// characters / \ : * ? " < > | and control characters are removed, whitespace
// becomes "_", runs of "_" collapse, and the result is cut to at most maxBytes
// bytes without splitting a UTF-8 sequence (maxBytes <= 0 means no limit).
// CJK and other printable characters are kept. The result may be empty.
func SanitizeName(s string, maxBytes int) string {
	var b strings.Builder
	b.Grow(len(s))
	lastUnderscore := false
	for _, r := range s {
		switch {
		// Whitespace first: tab and newline are control characters too, but
		// they separate words and should not glue them together.
		case r == '_' || unicode.IsSpace(r):
			if !lastUnderscore {
				b.WriteByte('_')
			}
			lastUnderscore = true
		case r == utf8.RuneError, unicode.IsControl(r), isInvisible(r):
			continue
		case strings.ContainsRune(`/\:*?"<>|`, r):
			continue
		default:
			b.WriteRune(r)
			lastUnderscore = false
		}
	}
	out := trimEdges(b.String())
	if maxBytes > 0 && len(out) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = trimEdges(out[:cut])
	}
	return out
}

// trimEdges drops leading and trailing separators. Dots go too: a leading dot
// hides the file, a trailing one is rejected by Windows, and a name made only
// of dots would be "." or "..".
func trimEdges(s string) string { return strings.Trim(s, "_.") }

// isInvisible covers format characters that are not "control" in Unicode
// terms but make a file name display differently from what it is (bidi
// overrides, zero-width marks, BOM).
func isInvisible(r rune) bool {
	switch {
	case r >= 0x200B && r <= 0x200F, r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0xFEFF:
		return true
	}
	return false
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// seqWidth is 2 digits, or more when the thread has over 99 messages, so that
// names sort in message order.
func seqWidth(n int) int { return max(2, len(strconv.Itoa(n))) }

// messageBase builds "<seq>_<date>_<time>_<sender>_<subject>" without an
// extension. The sequence number makes it unique within the thread no matter
// how the rest is truncated.
func messageBase(seq, width int, m *model.Message, loc *time.Location) string {
	var b strings.Builder
	num := strconv.Itoa(seq)
	b.WriteString(strings.Repeat("0", max(0, width-len(num))))
	b.WriteString(num)
	b.WriteByte('_')
	if m.Time.IsZero() {
		b.WriteString("0000-00-00_0000")
	} else {
		b.WriteString(m.Time.In(loc).Format("2006-01-02_1504"))
	}
	b.WriteByte('_')
	b.WriteString(orDefault(SanitizeName(m.Sender.Address, maxSenderBytes), unknownSender))
	b.WriteByte('_')
	room := max(maxBaseBytes-b.Len(), len(noSubject))
	b.WriteString(orDefault(SanitizeName(m.Subject, room), noSubject))
	return b.String()
}

// threadDirName builds "<date>_<subject>_<N>msg[_<threadID>]".
func threadDirName(first time.Time, subject string, n int, threadID string, loc *time.Location) string {
	date := "0000-00-00"
	if !first.IsZero() {
		date = first.In(loc).Format("2006-01-02")
	}
	tail := "_" + strconv.Itoa(n) + "msg"
	// The ID normally is ten hex digits, but it becomes a path component
	// and so gets the same treatment as untrusted text.
	if id := SanitizeName(threadID, 32); id != "" {
		tail += "_" + id
	}
	room := min(maxThreadSubjectBytes, maxThreadDirBytes-len(date)-1-len(tail))
	return date + "_" + orDefault(SanitizeName(subject, room), noSubject) + tail
}

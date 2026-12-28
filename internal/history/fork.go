package history

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// View is a conversation, or the part of it that a reference names.
type View struct {
	Conversation Conversation // sums up only the exchanges in Entries
	Entries      []Entry
	First        int // the turn of the first of Entries, 1-based
	// Carried is the earlier conversation that this one continues, see
	// Carried; it stays when all exchanges are cut.
	Carried string
}

// View finds the part of a conversation that ref names:
//
//	ID     all of it
//	ID#N   up to and including exchange N, as show and search number them
//	ID#-K  without the last K exchanges
//
// The one-shot queries of a day have nothing to do with each other, so there
// ID#N is exchange N alone.
func (s *Store) View(profile, ref string) (View, error) {
	c, err := s.Find(profile, ref)
	at, cut := 0, false
	if errors.Is(err, ErrNotFound) {
		// Session ids may have a # of their own, so the whole comes first.
		if i := strings.LastIndexByte(ref, '#'); i > 0 {
			n, nerr := strconv.Atoi(ref[i+1:])
			if nerr != nil {
				return View{}, fmt.Errorf("%q: want ID#N (up to exchange N) or ID#-K (without the last K)", ref)
			}
			// "-0" cuts nothing, "0" everything.
			at, cut = n, n != 0 || ref[i+1:] != "-0"
			c, err = s.Find(profile, ref[:i])
		}
	}
	if err != nil {
		return View{}, err
	}
	entries, err := Read(c.Path)
	if err != nil {
		return View{}, err
	}
	v := View{Conversation: c, Entries: entries, First: 1}
	if !c.OneShot {
		v.Carried = Carried(entries)
	}
	if !cut {
		return v, nil
	}
	total := len(entries)
	if c.OneShot {
		if at < 1 || at > total {
			return View{}, fmt.Errorf("%s has the exchanges 1 to %d, not %d", c.ID, total, at)
		}
		v.Entries, v.First = entries[at-1:at], at
	} else {
		keep := at
		if at < 0 {
			keep = total + at
		}
		if keep < 0 || keep > total {
			return View{}, fmt.Errorf("%s has only %d exchanges", c.ID, total)
		}
		if keep == 0 && v.Carried == "" {
			return View{}, fmt.Errorf("nothing of %s is left before its first exchange", c.ID)
		}
		v.Entries = entries[:keep]
	}
	sum := Conversation{ID: c.ID, Profile: c.Profile, OneShot: c.OneShot, Session: c.Session, Path: c.Path}
	for _, e := range v.Entries {
		b, err := json.Marshal(e)
		if err != nil {
			return View{}, err
		}
		sum.Bytes += int64(len(b)) + 1
		sum.add(e)
	}
	v.Conversation = sum
	return v, nil
}

// Fork writes the exchanges of a view to a new conversation of the same
// profile and leaves the original as it is.
func (s *Store) Fork(v View) (Conversation, error) {
	from := v.Conversation
	if len(v.Entries) == 0 {
		return Conversation{}, fmt.Errorf("no exchange of %s is left to copy", from.ID)
	}
	if from.OneShot && len(v.Entries) > 1 {
		return Conversation{}, fmt.Errorf("%s holds unrelated queries: name one of them, %s#N", from.ID, from.ID)
	}
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return Conversation{}, err
	}
	session := "fork-" + hex.EncodeToString(id)
	var b bytes.Buffer
	for _, e := range v.Entries {
		e.Session, e.Ephemeral = session, false
		line, err := json.Marshal(e)
		if err != nil {
			return Conversation{}, err
		}
		b.Write(append(line, '\n'))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(filepath.Dir(from.Path), session+Ext)
	if _, err := os.Lstat(path); err == nil {
		return Conversation{}, fmt.Errorf("%s exists already", session)
	}
	if err := writeFile(path, b.Bytes()); err != nil { // mode 0600
		return Conversation{}, err
	}
	return summarize(from.Profile, path, int64(b.Len()))
}

// CarryIntro starts the context of a conversation that continues another.
// Carried finds it again in files written long ago: do not reword it.
const CarryIntro = "This conversation continues one the user held earlier with another assistant. Carry on from where it stopped; the user's next message follows."

// soFar goes before the transcript in that context.
const soFar = "The conversation so far:\n\n"

// CarryContext is the context that continues a conversation: a summary of
// its older part (may be empty) and its latest exchanges.
func CarryContext(summary string, recent []Entry) string {
	var b strings.Builder
	b.WriteString(CarryIntro + "\n\n")
	if summary != "" {
		fmt.Fprintf(&b, "Summary of the earlier part:\n\n%s\n\n", strings.TrimSpace(summary))
	}
	if len(recent) > 0 {
		b.WriteString(soFar + Transcript(recent))
	}
	return b.String()
}

// Carried is the earlier conversation that the first messages of this one
// took along as their context, "" when it continues none. Only the system
// prompt of the exchange that began the conversation has it.
func Carried(entries []Entry) string {
	for _, e := range entries {
		if _, text, ok := strings.Cut(e.System, CarryIntro); ok {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), soFar))
		}
	}
	return ""
}

// Talk is what a conversation that continues this view has to know: the
// answered exchanges, after the earlier conversation if there was one.
func (v View) Talk() []Entry {
	talk := Answered(v.Entries)
	if v.Carried != "" {
		talk = append([]Entry{{Answer: v.Carried}}, talk...)
	}
	return talk
}

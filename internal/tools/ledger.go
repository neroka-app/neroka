package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Kinds of ledger entries.
const (
	KindImage = "image"
	KindChat  = "chat"
)

// Entry is one provider request and what it cost.
type Entry struct {
	Time             time.Time `json:"time"`
	Tool             string    `json:"tool"`
	Kind             string    `json:"kind"`
	CostUSD          float64   `json:"cost_usd"`
	CostKnown        bool      `json:"cost_known"`
	PromptTokens     int       `json:"prompt_tokens,omitempty"`
	CompletionTokens int       `json:"completion_tokens,omitempty"`
	RequestID        string    `json:"request_id,omitempty"`
}

// Day is the ledger of one UTC day.
type Day struct {
	Date    string  `json:"date"`
	Entries []Entry `json:"entries"`
}

// Spend is what the entries of one kind cost.
type Spend struct {
	USD     float64
	Count   int
	Unknown int // entries that came without a cost from the provider
}

// Spent sums the entries of one kind.
func (d Day) Spent(kind string) Spend {
	var spend Spend
	for _, entry := range d.Entries {
		if entry.Kind != kind {
			continue
		}
		spend.Count++
		if entry.CostKnown {
			spend.USD += entry.CostUSD
		} else {
			spend.Unknown++
		}
	}
	return spend
}

// ByTool sums the cost of every kind, per tool.
func (d Day) ByTool() map[string]float64 {
	totals := map[string]float64{}
	for _, entry := range d.Entries {
		totals[entry.Tool] += entry.CostUSD
	}
	return totals
}

// Ledger records what the provider charged, one JSON file per UTC day, in a
// private directory of the data directory. Image costs count towards the
// daily cap; chat costs are recorded only.
type Ledger struct {
	dir string
	mu  sync.Mutex
}

// NewLedger builds a ledger under dir, which is created on first use.
func NewLedger(dir string) *Ledger { return &Ledger{dir: dir} }

// Record appends an entry to the day of entry.Time, or of now when it is zero.
func (l *Ledger) Record(entry Entry) error {
	if entry.Time.IsZero() {
		entry.Time = time.Now()
	}
	day := entry.Time.UTC().Format(time.DateOnly)
	l.mu.Lock()
	defer l.mu.Unlock()
	book, err := l.read(day)
	if err != nil {
		return err
	}
	book.Entries = append(book.Entries, entry)
	return l.write(day, book)
}

// Day returns the ledger of the UTC day of t; an empty one when nothing was
// recorded that day.
func (l *Ledger) Day(t time.Time) (Day, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.read(t.UTC().Format(time.DateOnly))
}

// Spent returns what the entries of one kind cost on the UTC day of t.
func (l *Ledger) Spent(t time.Time, kind string) (Spend, error) {
	day, err := l.Day(t)
	if err != nil {
		return Spend{}, err
	}
	return day.Spent(kind), nil
}

func (l *Ledger) path(day string) string { return filepath.Join(l.dir, day+".json") }

func (l *Ledger) read(day string) (Day, error) {
	book := Day{Date: day}
	body, err := os.ReadFile(l.path(day))
	if errors.Is(err, os.ErrNotExist) {
		return book, nil
	}
	if err != nil {
		return Day{}, fmt.Errorf("read ledger %s: %w", l.path(day), err)
	}
	if parseErr := json.Unmarshal(body, &book); parseErr != nil {
		return Day{}, fmt.Errorf("parse ledger %s: %w", l.path(day), parseErr)
	}
	return book, nil
}

// write replaces the day's file atomically: a crash never leaves a ledger
// that cannot be read, which would reset the cap.
func (l *Ledger) write(day string, book Day) error {
	if err := os.MkdirAll(l.dir, dirMode); err != nil {
		return fmt.Errorf("create ledger dir %s: %w", l.dir, err)
	}
	body, err := json.MarshalIndent(book, "", "  ")
	if err != nil {
		return fmt.Errorf("encode ledger %s: %w", l.path(day), err)
	}
	tmp, err := os.CreateTemp(l.dir, day+".*.tmp")
	if err != nil {
		return fmt.Errorf("write ledger %s: %w", l.path(day), err)
	}
	name := tmp.Name()
	if _, writeErr := tmp.Write(append(body, '\n')); writeErr != nil {
		tmp.Close()
		os.Remove(name)
		return fmt.Errorf("write ledger %s: %w", name, writeErr)
	}
	if closeErr := tmp.Close(); closeErr != nil {
		os.Remove(name)
		return fmt.Errorf("write ledger %s: %w", name, closeErr)
	}
	if chmodErr := os.Chmod(name, fileMode); chmodErr != nil {
		os.Remove(name)
		return fmt.Errorf("write ledger %s: %w", name, chmodErr)
	}
	if renameErr := os.Rename(name, l.path(day)); renameErr != nil {
		os.Remove(name)
		return fmt.Errorf("write ledger %s: %w", l.path(day), renameErr)
	}
	return nil
}

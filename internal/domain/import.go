package domain

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"zenvosoft.com/retrofit-sensor-kit-dashboard/internal/platform/fault"
)

var layouts = []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02 15:04", "02.01.2006 15:04:05", "02.01.2006 15:04", "1/2/2006 15:04:05", "1/2/2006 15:04"}

func parseTime(s string) (time.Time, bool) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 1e9 && n < 1e10 {
		return time.Unix(n, 0), true
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// importMessages takes messages that a kit wrote to its memory card instead of
// sending them, one after the other.
func (s *Service) importMessages(kit string, raw []byte) (Receipt, error) {
	var sum Receipt
	var list []Message
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	for d.More() {
		var m Message
		if err := d.Decode(&m); err != nil {
			return sum, fault.Invalid("file", "Message %d cannot be read: %v", len(list)+1, err)
		}
		if m.Kit != "" && code(m.Kit) != code(kit) {
			return sum, fault.Invalid("file", "Message %d is from the kit %s.", len(list)+1, m.Kit)
		}
		for _, x := range m.Readings {
			if x.Ago != nil || x.At.IsZero() {
				return sum, fault.Invalid("file", "Message %d needs at for each reading. An age means nothing in a file.", len(list)+1)
			}
		}
		m.Kit = kit
		list = append(list, m)
	}
	for _, m := range list {
		x, err := s.Receive(m)
		if err != nil {
			return sum, err
		}
		sum.Accepted, sum.Skipped, sum.State, sum.Unknown = sum.Accepted+x.Accepted, sum.Skipped+x.Skipped, x.State, x.Unknown
	}
	return sum, nil
}

// ImportLog reads the file of a data logger: a table with a column named time
// and one column for each sensor. Times without a zone are local.
func (s *Service) ImportLog(kit string, raw []byte) (Receipt, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return Receipt{}, fault.Invalid("file", "This is not a text file in UTF-8.")
	}
	if x := bytes.TrimSpace(raw); len(x) > 0 && x[0] == '{' {
		return s.importMessages(kit, x)
	}
	head, _, _ := bytes.Cut(raw, []byte("\n"))
	r := csv.NewReader(bytes.NewReader(raw))
	r.TrimLeadingSpace = true
	comma := false // decimal comma
	for _, c := range []byte(";\t") {
		if bytes.IndexByte(head, c) >= 0 {
			r.Comma, comma = rune(c), true
			break
		}
	}
	rows, err := r.ReadAll()
	if err != nil {
		return Receipt{}, fault.Invalid("file", "The table cannot be read: %v", err)
	}
	if len(rows) < 2 {
		return Receipt{}, fault.Invalid("file", "The table needs a line with column names and at least one reading.")
	}
	at := -1
	for i, h := range rows[0] {
		rows[0][i] = strings.TrimSpace(h)
		if strings.EqualFold(rows[0][i], "time") {
			at = i
		}
	}
	if at < 0 {
		return Receipt{}, fault.Invalid("file", "There is no column named time.")
	}
	var sum Receipt
	m := Message{Kit: kit}
	send := func() error {
		if len(m.Readings) == 0 {
			return nil
		}
		x, err := s.Receive(m)
		if err != nil {
			return err
		}
		sum.Accepted, sum.Skipped, sum.State, sum.Unknown = sum.Accepted+x.Accepted, sum.Skipped+x.Skipped, x.State, x.Unknown
		m.Readings = nil
		return nil
	}
	var all []Reading
	for n, row := range rows[1:] {
		t, ok := parseTime(strings.TrimSpace(row[at]))
		if !ok {
			return sum, fault.Invalid("file", "Line %d: the time %q is not known. Use 2026-03-01 06:00:00.", n+2, row[at])
		}
		x := Reading{At: t, Values: map[string]float64{}}
		for i, cell := range row {
			if cell = strings.TrimSpace(cell); i == at || cell == "" || rows[0][i] == "" {
				continue
			}
			if comma {
				cell = strings.Replace(cell, ",", ".", 1)
			}
			v, err := strconv.ParseFloat(cell, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return sum, fault.Invalid("file", "Line %d: %q is not a number.", n+2, row[i])
			}
			x.Values[rows[0][i]] = v
		}
		if len(x.Values) == 0 {
			continue
		}
		if len(all) > 0 && !t.After(all[len(all)-1].At) {
			return sum, fault.Invalid("file", "Line %d: the times must go up.", n+2)
		}
		all = append(all, x)
	}
	if len(all) == 0 {
		return sum, fault.Invalid("file", "There are no values in the table.")
	}
	// The whole file is checked, so only a wrong kit or clock can stop it now.
	for _, x := range all {
		if m.Readings = append(m.Readings, x); len(m.Readings) == MaxReadings {
			if err := send(); err != nil {
				return sum, err
			}
		}
	}
	return sum, send()
}

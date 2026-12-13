package util

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"cocon.xebi.io/pkg/sdk"
)

// DateTime formats, shifts and compares dates.
type DateTime struct{}

func (DateTime) Describe() sdk.Description {
	return sdk.Description{Type: "util.dateTime", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Date & Time", Category: "transform",
		Description: "Formats dates, adds or subtracts durations, computes differences and rounds to the start of a period.",
		Inputs:      mainPort, Outputs: mainPort, Idempotent: true,
		Params: schema(`{"type":"object","properties":{
			"operation":{"enum":["format","add","subtract","diff","startOf"],"default":"format"},
			"value":{"description":"the date: RFC 3339 text, a date-time value, Unix seconds, or empty for now"},
			"inputFormat":{"type":"string","description":"pattern to read value with, e.g. dd.MM.yyyy HH:mm (default RFC 3339)"},
			"format":{"type":"string","default":"iso","description":"iso, unix, unixMs, date, or a pattern: yyyy yy MMMM MMM MM M dd d EEEE EEE HH H hh h mm m ss s SSS a ZZ Z z, 'literal'"},
			"timezone":{"type":"string","default":"UTC","description":"IANA time zone for reading, formatting and startOf"},
			"amount":{"type":"number","description":"add, subtract"},
			"unit":{"enum":["years","months","weeks","days","hours","minutes","seconds","milliseconds"],"default":"days"},
			"to":{"description":"diff: the second date (default now); the result is to − value in unit"},
			"field":{"type":"string","default":"date","description":"where the result is written"}},
			"additionalProperties":false}`)}
}

type dateParams struct {
	Operation   string   `json:"operation"`
	Value       any      `json:"value"`
	InputFormat string   `json:"inputFormat"`
	Format      string   `json:"format"`
	Timezone    string   `json:"timezone"`
	Amount      *float64 `json:"amount"`
	Unit        string   `json:"unit"`
	To          any      `json:"to"`
	Field       string   `json:"field"`
}

func (DateTime) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItem(ctx, in, out, func(_ context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		var p dateParams
		for _, name := range []string{"operation", "value", "inputFormat", "format", "timezone", "amount", "unit", "to", "field"} {
			v, ok, err := in.Param(name, i)
			if err != nil {
				return nil, sdk.Permanent(err)
			}
			if !ok {
				continue
			}
			if err := assign(&p, name, v); err != nil {
				return nil, sdk.Permanent(err)
			}
		}
		res, err := p.run(time.Now())
		if err != nil {
			return nil, sdk.Permanent(err)
		}
		return []sdk.Item{with(it, orDefault(p.Field, "date"), res)}, nil
	})
}

// assign sets one parameter; values that are not plain JSON (dates) stay as they are.
func assign(p *dateParams, name string, v any) error {
	switch name {
	case "value":
		p.Value = v
		return nil
	case "to":
		p.To = v
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dst := map[string]any{"operation": &p.Operation, "inputFormat": &p.InputFormat, "format": &p.Format,
		"timezone": &p.Timezone, "amount": &p.Amount, "unit": &p.Unit, "field": &p.Field}[name]
	if err := json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("parameter %s: %w", name, err)
	}
	return nil
}

func (p dateParams) run(now time.Time) (any, error) {
	loc, err := time.LoadLocation(orDefault(p.Timezone, "UTC"))
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q", p.Timezone)
	}
	t, err := readDate(p.Value, p.InputFormat, loc, now)
	if err != nil {
		return nil, fmt.Errorf("value: %w", err)
	}
	t = t.In(loc)
	unit := orDefault(p.Unit, "days")
	switch orDefault(p.Operation, "format") {
	case "format":
	case "add", "subtract":
		if p.Amount == nil {
			return nil, fmt.Errorf("amount is required for %s", p.Operation)
		}
		n := *p.Amount
		if p.Operation == "subtract" {
			n = -n
		}
		if t, err = shift(t, n, unit); err != nil {
			return nil, err
		}
	case "startOf":
		if t, err = startOf(t, unit); err != nil {
			return nil, err
		}
	case "diff":
		to, err := readDate(p.To, p.InputFormat, loc, now)
		if err != nil {
			return nil, fmt.Errorf("to: %w", err)
		}
		return diff(t, to.In(loc), unit)
	default:
		return nil, fmt.Errorf("unknown operation %q", p.Operation)
	}
	return formatDate(t, orDefault(p.Format, "iso"))
}

// readDate accepts empty (now), time.Time, Unix seconds and text (RFC 3339,
// a date yyyy-MM-dd, or the input pattern).
func readDate(v any, pattern string, loc *time.Location, now time.Time) (time.Time, error) {
	switch t := v.(type) {
	case nil:
		return now, nil
	case time.Time:
		return t, nil
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return time.Time{}, err
		}
		return unix(f), nil
	case float64:
		return unix(t), nil
	case int:
		return time.Unix(int64(t), 0), nil
	case string:
		s := strings.TrimSpace(t)
		if s == "" || s == "now" {
			return now, nil
		}
		if pattern != "" {
			layout, err := goLayout(pattern)
			if err != nil {
				return time.Time{}, err
			}
			return time.ParseInLocation(layout, s, loc)
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
			if d, err := time.ParseInLocation(layout, s, loc); err == nil {
				return d, nil
			}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return unix(f), nil
		}
		return time.Time{}, fmt.Errorf("cannot read %q as a date; set inputFormat", s)
	}
	return time.Time{}, fmt.Errorf("cannot read %T as a date", v)
}

func unix(f float64) time.Time {
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(frac*1e9))
}

func shift(t time.Time, n float64, unit string) (time.Time, error) {
	whole := n == math.Trunc(n)
	switch unit {
	case "years", "months":
		if !whole {
			return t, fmt.Errorf("amount must be whole for %s", unit)
		}
		if unit == "years" {
			return t.AddDate(int(n), 0, 0), nil
		}
		return t.AddDate(0, int(n), 0), nil
	case "weeks", "days":
		if !whole {
			return t, fmt.Errorf("amount must be whole for %s", unit)
		}
		if unit == "weeks" {
			n *= 7
		}
		return t.AddDate(0, 0, int(n)), nil // calendar days: keeps the wall clock across DST
	}
	d, err := unitDuration(unit)
	if err != nil {
		return t, err
	}
	return t.Add(time.Duration(n * float64(d))), nil
}

func unitDuration(unit string) (time.Duration, error) {
	switch unit {
	case "hours":
		return time.Hour, nil
	case "minutes":
		return time.Minute, nil
	case "seconds":
		return time.Second, nil
	case "milliseconds":
		return time.Millisecond, nil
	}
	return 0, fmt.Errorf("unknown unit %q", unit)
}

func startOf(t time.Time, unit string) (time.Time, error) {
	y, m, d := t.Date()
	loc := t.Location()
	switch unit {
	case "years":
		return time.Date(y, 1, 1, 0, 0, 0, 0, loc), nil
	case "months":
		return time.Date(y, m, 1, 0, 0, 0, 0, loc), nil
	case "weeks": // ISO weeks start on Monday
		wd := (int(t.Weekday()) + 6) % 7
		return time.Date(y, m, d-wd, 0, 0, 0, 0, loc), nil
	case "days":
		return time.Date(y, m, d, 0, 0, 0, 0, loc), nil
	case "hours":
		return time.Date(y, m, d, t.Hour(), 0, 0, 0, loc), nil
	case "minutes":
		return time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, loc), nil
	case "seconds":
		return time.Date(y, m, d, t.Hour(), t.Minute(), t.Second(), 0, loc), nil
	}
	return t, fmt.Errorf("startOf does not support unit %q", unit)
}

// diff is to − from: whole calendar months or years, fractional days and weeks
// (by elapsed time), whole smaller units.
func diff(from, to time.Time, unit string) (any, error) {
	switch unit {
	case "years", "months":
		months := (to.Year()-from.Year())*12 + int(to.Month()) - int(from.Month())
		if months > 0 && to.Before(from.AddDate(0, months, 0)) {
			months--
		} else if months < 0 && to.After(from.AddDate(0, months, 0)) {
			months++
		}
		if unit == "years" {
			return months / 12, nil
		}
		return months, nil
	case "weeks", "days":
		days := to.Sub(from).Hours() / 24
		if unit == "weeks" {
			return days / 7, nil
		}
		return days, nil
	}
	d, err := unitDuration(unit)
	if err != nil {
		return nil, err
	}
	return int64(to.Sub(from) / d), nil
}

func formatDate(t time.Time, format string) (any, error) {
	switch format {
	case "iso":
		return t.Format(time.RFC3339Nano), nil
	case "unix":
		return t.Unix(), nil
	case "unixMs":
		return t.UnixMilli(), nil
	case "date":
		return t.Format("2006-01-02"), nil
	}
	return formatPattern(t, format)
}

// tokens are the pattern letters, longest first.
var tokens = []string{"yyyy", "yy", "MMMM", "MMM", "MM", "M", "dd", "d", "EEEE", "EEE", "HH", "H", "hh", "h", "mm", "m", "ss", "s", "SSS", "a", "ZZ", "Z", "z"}

// scan splits a pattern into tokens and literal text ('quoted', or any
// character that is not a pattern letter).
func scan(pattern string, token func(string), literal func(string)) error {
	for i := 0; i < len(pattern); {
		if pattern[i] == '\'' {
			end := strings.IndexByte(pattern[i+1:], '\'')
			if end < 0 {
				return fmt.Errorf("unterminated quote in pattern %q", pattern)
			}
			literal(pattern[i+1 : i+1+end])
			i += end + 2
			continue
		}
		matched := false
		for _, tok := range tokens {
			if strings.HasPrefix(pattern[i:], tok) {
				token(tok)
				i += len(tok)
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		c := pattern[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return fmt.Errorf("unknown pattern letter %q in %q (quote literal text with ')", c, pattern)
		}
		literal(string(c))
		i++
	}
	return nil
}

func formatPattern(t time.Time, pattern string) (string, error) {
	var b strings.Builder
	h12 := t.Hour() % 12
	if h12 == 0 {
		h12 = 12
	}
	err := scan(pattern, func(tok string) {
		switch tok {
		case "yyyy":
			fmt.Fprintf(&b, "%04d", t.Year())
		case "yy":
			fmt.Fprintf(&b, "%02d", t.Year()%100)
		case "MMMM":
			b.WriteString(t.Month().String())
		case "MMM":
			b.WriteString(t.Month().String()[:3])
		case "MM":
			fmt.Fprintf(&b, "%02d", int(t.Month()))
		case "M":
			fmt.Fprint(&b, int(t.Month()))
		case "dd":
			fmt.Fprintf(&b, "%02d", t.Day())
		case "d":
			fmt.Fprint(&b, t.Day())
		case "EEEE":
			b.WriteString(t.Weekday().String())
		case "EEE":
			b.WriteString(t.Weekday().String()[:3])
		case "HH":
			fmt.Fprintf(&b, "%02d", t.Hour())
		case "H":
			fmt.Fprint(&b, t.Hour())
		case "hh":
			fmt.Fprintf(&b, "%02d", h12)
		case "h":
			fmt.Fprint(&b, h12)
		case "mm":
			fmt.Fprintf(&b, "%02d", t.Minute())
		case "m":
			fmt.Fprint(&b, t.Minute())
		case "ss":
			fmt.Fprintf(&b, "%02d", t.Second())
		case "s":
			fmt.Fprint(&b, t.Second())
		case "SSS":
			fmt.Fprintf(&b, "%03d", t.Nanosecond()/1e6)
		case "a":
			b.WriteString(t.Format("PM"))
		case "ZZ":
			b.WriteString(t.Format("-07:00"))
		case "Z":
			b.WriteString(t.Format("-0700"))
		case "z":
			b.WriteString(t.Format("MST"))
		}
	}, func(s string) { b.WriteString(s) })
	return b.String(), err
}

// goLayout turns a pattern into a Go layout for parsing.
func goLayout(pattern string) (string, error) {
	layout := map[string]string{"yyyy": "2006", "yy": "06", "MMMM": "January", "MMM": "Jan", "MM": "01", "M": "1", "dd": "02", "d": "2",
		"EEEE": "Monday", "EEE": "Mon", "HH": "15", "H": "15", "hh": "03", "h": "3", "mm": "04", "m": "4", "ss": "05", "s": "5",
		"SSS": ".000", "a": "PM", "ZZ": "-07:00", "Z": "-0700", "z": "MST"}
	var b strings.Builder
	err := scan(pattern, func(tok string) {
		if tok == "SSS" && strings.HasSuffix(b.String(), ".") { // "ss.SSS": Go writes the dot itself
			s := b.String()
			b.Reset()
			b.WriteString(s[:len(s)-1])
		}
		b.WriteString(layout[tok])
	}, func(s string) { b.WriteString(s) })
	return b.String(), err
}

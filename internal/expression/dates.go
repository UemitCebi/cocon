package expression

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Date functions (ADR 0022). Expressions never call Go methods; dates are
// handled with these functions, and patterns use letters as in Unicode LDML
// (yyyy-MM-dd HH:mm:ss), not Go's reference layout:
//
//	now()                            current time in the workflow time zone
//	date(v[, pattern[, timeZone]])   parse a string (keeps an offset it contains;
//	                                 values without one are read in the zone)
//	formatDate(t, pattern[, timeZone])  in the workflow time zone unless given
//	dateAdd(t, amount, unit)         unit: milliseconds … years (singular ok)
//	dateDiff(from, to, unit)         to − from in milliseconds … weeks (float)
//
// Times render as RFC 3339 everywhere (Stringify, JSON).

// patternTokens maps LDML pattern letters to Go layout elements, longest first.
var patternTokens = []struct{ ldml, layout string }{
	{"yyyy", "2006"}, {"yy", "06"},
	{"MMMM", "January"}, {"MMM", "Jan"}, {"MM", "01"}, {"M", "1"},
	{"dd", "02"}, {"d", "2"},
	{"EEEE", "Monday"}, {"EEE", "Mon"},
	{"HH", "15"}, {"hh", "03"}, {"h", "3"},
	{"mm", "04"}, {"m", "4"},
	{"ss", "05"}, {"s", "5"},
	{"SSSSSSSSS", "000000000"}, {"SSSSSS", "000000"}, {"SSS", "000"},
	{"a", "PM"},
	{"XXX", "Z07:00"}, {"XX", "Z0700"}, {"X", "Z07"}, {"ZZZ", "-07:00"}, {"Z", "-0700"},
	{"z", "MST"},
}

// goLayoutWords would be read as layout elements by Go if they appeared in
// literal text, so literal text must not contain them.
var goLayoutWords = []string{"Jan", "Mon", "MST", "PM", "pm"}

// layoutOf converts an LDML pattern into a Go time layout. Letters outside
// quotes must be pattern letters; literal text goes in single quotes ('T',
// 'at'), and ” is a single quote. Digits are not allowed in literal text
// because Go would read them as layout elements.
func layoutOf(pattern string) (string, error) {
	if pattern == "" {
		return "", errors.New("empty date pattern")
	}
	var b strings.Builder
	for i := 0; i < len(pattern); {
		c := pattern[i]
		switch {
		case c == '\'':
			end := strings.IndexByte(pattern[i+1:], '\'')
			if end < 0 {
				return "", fmt.Errorf("date pattern %q: unterminated quote", pattern)
			}
			lit := pattern[i+1 : i+1+end]
			if lit == "" {
				lit = "'"
			}
			if err := checkLiteral(pattern, lit); err != nil {
				return "", err
			}
			b.WriteString(lit)
			i += end + 2
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			n := 1
			for i+n < len(pattern) && pattern[i+n] == c {
				n++
			}
			run := pattern[i : i+n]
			layout, ok := "", false
			for _, t := range patternTokens {
				if t.ldml == run {
					layout, ok = t.layout, true
					break
				}
			}
			if !ok {
				return "", fmt.Errorf("date pattern %q: unknown pattern %q (quote literal text: 'T')", pattern, run)
			}
			if strings.HasPrefix(layout, "000") && !strings.HasSuffix(b.String(), ".") && !strings.HasSuffix(b.String(), ",") {
				return "", fmt.Errorf("date pattern %q: fractional seconds must follow '.' or ','", pattern)
			}
			b.WriteString(layout)
			i += n
		case c >= '0' && c <= '9':
			return "", fmt.Errorf("date pattern %q: digits must not appear in a pattern", pattern)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), nil
}

func checkLiteral(pattern, lit string) error {
	if strings.ContainsAny(lit, "0123456789") {
		return fmt.Errorf("date pattern %q: digits are not allowed in literal text", pattern)
	}
	for _, w := range goLayoutWords {
		if strings.Contains(lit, w) {
			return fmt.Errorf("date pattern %q: literal text %q is not supported", pattern, lit)
		}
	}
	return nil
}

// dateLayouts are tried in order when date() gets no pattern.
var dateLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02", "15:04:05", time.RFC1123, time.RFC1123Z, time.RFC822, time.RFC850}

// zoneArg loads an IANA time zone; "" and "Local" (the host's zone) are
// rejected so results never depend on the worker host.
func zoneArg(v any) (*time.Location, error) {
	name := fmt.Sprint(v)
	if name == "" || strings.EqualFold(name, "local") {
		return nil, fmt.Errorf("unknown time zone %q", name)
	}
	l, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q", name)
	}
	return l, nil
}

// parseDate implements date(value), date(value, pattern) and
// date(value, pattern, timeZone). Values without a zone are read in loc.
func parseDate(loc *time.Location, args ...any) (time.Time, error) {
	if len(args) == 3 {
		l, err := zoneArg(args[2])
		if err != nil {
			return time.Time{}, fmt.Errorf("date: %w", err)
		}
		loc = l
	}
	switch v := args[0].(type) {
	case time.Time:
		return v.In(loc), nil
	case string:
		if len(args) >= 2 {
			layout, err := layoutOf(fmt.Sprint(args[1]))
			if err != nil {
				return time.Time{}, fmt.Errorf("date: %w", err)
			}
			t, err := time.ParseInLocation(layout, v, loc)
			if err != nil {
				return time.Time{}, fmt.Errorf("date: cannot parse %q with pattern %q", v, args[1])
			}
			return t, nil
		}
		for _, layout := range dateLayouts {
			if t, err := time.ParseInLocation(layout, v, loc); err == nil {
				return t, nil
			}
		}
		return time.Time{}, fmt.Errorf("date: cannot parse %q", v)
	default:
		return time.Time{}, fmt.Errorf("date: expected a string or time, got %s", typeName(args[0]))
	}
}

// toTime accepts a time or a string date() can parse without a pattern.
func toTime(fn string, loc *time.Location, v any) (time.Time, error) {
	switch t := v.(type) {
	case time.Time:
		return t, nil
	case string:
		return parseDate(loc, t)
	default:
		return time.Time{}, fmt.Errorf("%s: expected a date, got %s", fn, typeName(v))
	}
}

func formatDate(loc *time.Location, args ...any) (string, error) {
	t, err := toTime("formatDate", loc, args[0])
	if err != nil {
		return "", err
	}
	layout, err := layoutOf(fmt.Sprint(args[1]))
	if err != nil {
		return "", fmt.Errorf("formatDate: %w", err)
	}
	zone := loc
	if len(args) == 3 {
		if zone, err = zoneArg(args[2]); err != nil {
			return "", fmt.Errorf("formatDate: %w", err)
		}
	}
	return t.In(zone).Format(layout), nil
}

var fixedUnits = map[string]time.Duration{
	"millisecond": time.Millisecond, "second": time.Second, "minute": time.Minute,
	"hour": time.Hour, "day": 24 * time.Hour, "week": 7 * 24 * time.Hour,
}

func unitOf(v any) string { return strings.TrimSuffix(fmt.Sprint(v), "s") }

func toFloat(fn string, v any) (float64, error) {
	switch n := v.(type) {
	case int:
		return float64(n), nil
	case float64:
		return n, nil
	default:
		return 0, fmt.Errorf("%s: expected a number, got %s", fn, typeName(v))
	}
}

// dateAdd adds amount units; days, months and years follow the calendar in
// the time's zone (a day can be 23 or 25 hours across DST changes).
func dateAdd(loc *time.Location, args ...any) (time.Time, error) {
	t, err := toTime("dateAdd", loc, args[0])
	if err != nil {
		return time.Time{}, err
	}
	amount, err := toFloat("dateAdd", args[1])
	if err != nil {
		return time.Time{}, err
	}
	whole := int(amount)
	switch u := unitOf(args[2]); u {
	case "day", "week", "month", "year":
		if float64(whole) != amount {
			return time.Time{}, fmt.Errorf("dateAdd: %ss need a whole number, got %v", u, amount)
		}
		switch u {
		case "day":
			return t.AddDate(0, 0, whole), nil
		case "week":
			return t.AddDate(0, 0, 7*whole), nil
		case "month":
			return t.AddDate(0, whole, 0), nil
		default:
			return t.AddDate(whole, 0, 0), nil
		}
	default:
		d, ok := fixedUnits[u]
		if !ok {
			return time.Time{}, fmt.Errorf("dateAdd: unknown unit %v", args[2])
		}
		return t.Add(time.Duration(amount * float64(d))), nil
	}
}

// dateDiff returns to − from in a fixed unit (milliseconds … weeks).
func dateDiff(loc *time.Location, args ...any) (float64, error) {
	from, err := toTime("dateDiff", loc, args[0])
	if err != nil {
		return 0, err
	}
	to, err := toTime("dateDiff", loc, args[1])
	if err != nil {
		return 0, err
	}
	d, ok := fixedUnits[unitOf(args[2])]
	if !ok {
		return 0, fmt.Errorf("dateDiff: unknown unit %v (milliseconds … weeks)", args[2])
	}
	return float64(to.Sub(from)) / float64(d), nil
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "nil"
	case string:
		return "string"
	case int, float64:
		return "number"
	case bool:
		return "bool"
	case time.Time:
		return "date"
	case map[string]any:
		return "map"
	case []any:
		return "array"
	default:
		return fmt.Sprintf("%T", v)
	}
}

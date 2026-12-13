package trigger

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"cocon.xebi.io/internal/workflow"
)

// ScheduleType is the schedule trigger node type.
const ScheduleType = "core.scheduleTrigger"

// MinInterval is the shortest fixed interval of a schedule.
const MinInterval = time.Minute

// Overlap policies of a schedule.
const (
	OverlapSkip  = "skip"
	OverlapAllow = "allow"
)

// Schedule is the registration of one schedule trigger node.
type Schedule struct {
	NodeID   string
	Spec     Spec
	Overlap  string // skip | allow
	Timezone string // IANA name, "UTC" by default
}

// Spec is a parsed schedule: a cron expression or a fixed interval,
// evaluated in a time zone.
type Spec struct {
	text     string // "cron:<expr>" or "every:<duration>"
	cron     cron.Schedule
	interval time.Duration
	loc      *time.Location
}

// String is the canonical form stored with the registration; together with
// the time zone it decides whether a republish keeps the next run time.
func (s Spec) String() string { return s.text }

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// ParseSpec parses the canonical form ("cron:…" or "every:…") in a time zone.
func ParseSpec(text, timezone string) (Spec, error) {
	loc, err := time.LoadLocation(orUTC(timezone))
	if err != nil {
		return Spec{}, fmt.Errorf("unknown time zone %q", timezone)
	}
	kind, val, _ := strings.Cut(text, ":")
	s := Spec{text: text, loc: loc}
	switch kind {
	case "cron":
		if strings.Contains(val, "TZ=") {
			return Spec{}, errors.New("cron expressions use the workflow's time zone; remove TZ=")
		}
		if s.cron, err = cronParser.Parse(val); err != nil {
			return Spec{}, fmt.Errorf("invalid cron expression %q: %w", val, err)
		}
		if _, every := s.cron.(cron.ConstantDelaySchedule); every {
			return Spec{}, errors.New("use the interval parameter instead of @every")
		}
	case "every":
		d, err := time.ParseDuration(val)
		if err != nil || d < MinInterval {
			return Spec{}, fmt.Errorf("interval must be a duration of at least %s, got %q", MinInterval, val)
		}
		s.interval = d
	default:
		return Spec{}, fmt.Errorf("unknown schedule %q", text)
	}
	return s, nil
}

func orUTC(tz string) string {
	if tz == "" {
		return "UTC"
	}
	return tz
}

// First is the first run time after activation at now.
func (s Spec) First(now time.Time) time.Time {
	if s.cron != nil {
		return s.cron.Next(now.In(s.loc))
	}
	return now.Add(s.interval)
}

// After is the run time following a firing that was due at due and happened
// at now. Missed run times are not caught up one by one: a schedule that was
// due long ago fires once, then continues from now (ADR 0023).
func (s Spec) After(due, now time.Time) time.Time {
	if s.cron != nil {
		return s.cron.Next(now.In(s.loc))
	}
	if next := due.Add(s.interval); next.After(now) {
		return next // keeps the rhythm when the firing was on time
	}
	return now.Add(s.interval)
}

// IsSchedule reports whether n is a schedule trigger node.
func IsSchedule(n workflow.Node) bool { return typeName(n) == ScheduleType }

// ParseSchedule reads the registration of a schedule trigger node;
// timezone is the workflow's settings.timezone.
func ParseSchedule(n workflow.Node, timezone string) (Schedule, error) {
	sc := Schedule{NodeID: n.ID, Timezone: orUTC(timezone)}
	expr, err := literal(n, "cron", "")
	if err != nil {
		return sc, err
	}
	every, err := literal(n, "interval", "")
	if err != nil {
		return sc, err
	}
	var text string
	switch {
	case expr != "" && every != "":
		return sc, &paramError{"interval", "set either cron or interval, not both"}
	case expr != "":
		text = "cron:" + strings.Join(strings.Fields(expr), " ")
	case every != "":
		text = "every:" + every
	default:
		return sc, &paramError{"cron", "set cron or interval"}
	}
	if sc.Spec, err = ParseSpec(text, sc.Timezone); err != nil {
		name := "cron"
		if every != "" {
			name = "interval"
		}
		return sc, &paramError{name, err.Error()}
	}
	if sc.Overlap, err = literal(n, "overlap", OverlapSkip); err != nil {
		return sc, err
	}
	if sc.Overlap != OverlapSkip && sc.Overlap != OverlapAllow {
		return sc, &paramError{"overlap", "must be skip or allow"}
	}
	return sc, nil
}

package trigger_test

import (
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/trigger"
	"cocon.xebi.io/internal/workflow"
)

func sched(params map[string]any) workflow.Node {
	return workflow.Node{ID: "s", Type: "core.scheduleTrigger@1", Name: "s", Params: params}
}

func TestParseSchedule(t *testing.T) {
	sc, err := trigger.ParseSchedule(sched(map[string]any{"cron": " 0  9 * * 1-5 "}), "Europe/Berlin")
	if err != nil || sc.Spec.String() != "cron:0 9 * * 1-5" || sc.Overlap != "skip" || sc.Timezone != "Europe/Berlin" {
		t.Fatalf("%+v %v", sc, err)
	}
	sc, err = trigger.ParseSchedule(sched(map[string]any{"interval": "15m", "overlap": "allow"}), "")
	if err != nil || sc.Spec.String() != "every:15m" || sc.Overlap != "allow" || sc.Timezone != "UTC" {
		t.Fatalf("%+v %v", sc, err)
	}
	if _, err := trigger.ParseSchedule(sched(map[string]any{"cron": "@daily"}), ""); err != nil {
		t.Errorf("descriptor: %v", err)
	}
	for name, tt := range map[string]struct {
		params map[string]any
		tz     string
		field  string
	}{
		"none":         {nil, "", "cron"},
		"both":         {map[string]any{"cron": "* * * * *", "interval": "1h"}, "", "interval"},
		"bad cron":     {map[string]any{"cron": "61 * * * *"}, "", "cron"},
		"six fields":   {map[string]any{"cron": "0 0 9 * * *"}, "", "cron"},
		"every":        {map[string]any{"cron": "@every 5m"}, "", "cron"},
		"own zone":     {map[string]any{"cron": "TZ=Asia/Tokyo 0 9 * * *"}, "", "cron"},
		"short":        {map[string]any{"interval": "30s"}, "", "interval"},
		"not duration": {map[string]any{"interval": "daily"}, "", "interval"},
		"expression":   {map[string]any{"cron": "{{ vars.c }}"}, "", "cron"},
		"overlap":      {map[string]any{"interval": "1h", "overlap": "queue"}, "", "overlap"},
		"bad zone":     {map[string]any{"interval": "1h"}, "Mars/Base", "interval"},
	} {
		_, issues := trigger.Collect(&workflow.Definition{Nodes: []workflow.Node{sched(tt.params)}, Settings: workflow.Settings{Timezone: tt.tz}})
		if len(issues) != 1 || issues[0].Path != "nodes[0].params."+tt.field || issues[0].Severity != workflow.SeverityError {
			t.Errorf("%s: issues = %v", name, issues)
		}
	}
}

func TestCronInTimeZone(t *testing.T) {
	spec, err := trigger.ParseSpec("cron:30 2 * * *", "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// 02:30 does not exist on 2026-03-29 in Berlin (clocks jump 02:00 → 03:00).
	before := time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC)
	got := spec.First(before)
	berlin, _ := time.LoadLocation("Europe/Berlin")
	if want := time.Date(2026, 3, 29, 3, 0, 0, 0, berlin); !got.Equal(want) && !got.Equal(time.Date(2026, 3, 30, 2, 30, 0, 0, berlin)) {
		t.Errorf("DST gap: got %s", got)
	}
	// An ordinary day: 02:30 Berlin = 00:30 UTC in summer.
	got = spec.First(time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC))
	if want := time.Date(2026, 7, 2, 0, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("summer: got %s, want %s", got, want)
	}
}

func TestCatchUpOnce(t *testing.T) {
	now := time.Date(2026, 1, 10, 10, 37, 12, 0, time.UTC)
	cronSpec, _ := trigger.ParseSpec("cron:*/5 * * * *", "UTC")
	// Due at 08:00, fired at 10:37 after downtime: the next run is 10:40,
	// not 08:05.
	if got := cronSpec.After(time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC), now); !got.Equal(time.Date(2026, 1, 10, 10, 40, 0, 0, time.UTC)) {
		t.Errorf("cron after downtime: %s", got)
	}
	every, _ := trigger.ParseSpec("every:1h", "UTC")
	due := now.Add(-2 * time.Second) // on time: keep the rhythm
	if got := every.After(due, now); !got.Equal(due.Add(time.Hour)) {
		t.Errorf("interval on time: %s", got)
	}
	if got := every.After(now.Add(-5*time.Hour), now); !got.Equal(now.Add(time.Hour)) {
		t.Errorf("interval after downtime: %s", got)
	}
	if got := every.First(now); !got.Equal(now.Add(time.Hour)) {
		t.Errorf("interval first: %s", got)
	}
	if _, err := trigger.ParseSpec("hourly", "UTC"); err == nil || !strings.Contains(err.Error(), "unknown schedule") {
		t.Errorf("unknown kind: %v", err)
	}
}

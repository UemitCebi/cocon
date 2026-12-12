// Package trigger reads trigger registrations from workflow definitions:
// the webhooks and schedules an active workflow exposes (ADR 0023). It is
// pure: no database, and times are passed in by the caller.
package trigger

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"cocon.xebi.io/internal/workflow"
)

// Node types that register triggers.
const (
	WebhookType = "core.webhookTrigger"
)

// Issue codes of trigger validation.
const (
	CodeWebhookNoAuth    = "webhook_no_auth"
	CodeWebhookDuplicate = "webhook_duplicate"
)

// Response modes of a webhook.
const (
	RespondImmediately = "immediately"
	RespondLastNode    = "lastNode"
	RespondNode        = "responseNode"
)

// Webhook is the registration of one webhook trigger node.
type Webhook struct {
	NodeID string
	Method string // upper case
	// Path below /v1/hooks/{tenant}/; empty means the engine generates one.
	Path         string
	ResponseMode string // immediately | lastNode | responseNode
	ResponseData string // firstItem | allItems (lastNode)
	// DedupHeader names a request header whose value deduplicates deliveries.
	DedupHeader string
	// RateLimitPerMinute overrides the installation default (0 = default).
	RateLimitPerMinute int
	// Auth reports whether the node has an auth credential.
	Auth bool
}

// Set is every trigger registration of a definition.
type Set struct {
	Webhooks  []Webhook
	Schedules []Schedule
}

// Methods a webhook can accept.
var Methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}

var pathRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]*(/[A-Za-z0-9._~-]+)*$`)

// MaxPathLen bounds a webhook path.
const MaxPathLen = 200

// ValidPath reports whether p can be a webhook path.
func ValidPath(p string) bool {
	return len(p) <= MaxPathLen && pathRE.MatchString(p) && !slices.Contains(strings.Split(p, "/"), "..")
}

// typeName returns the type name without version ("core.webhookTrigger").
func typeName(n workflow.Node) string {
	name, _, _ := strings.Cut(n.Type, "@")
	return name
}

// IsWebhook reports whether n is a webhook trigger node.
func IsWebhook(n workflow.Node) bool { return typeName(n) == WebhookType }

// Collect returns the registrations of def and the problems found. Errors
// block publishing; warnings (a webhook without authentication) do not.
func Collect(def *workflow.Definition) (Set, workflow.Issues) {
	var set Set
	var issues workflow.Issues
	routes := map[string]int{}
	for i, n := range def.Nodes {
		path := func(p string) string { return fmt.Sprintf("nodes[%d].%s", i, p) }
		paramIssue := func(err error) {
			field := "params"
			var pe *paramError
			if errors.As(err, &pe) {
				field = "params." + pe.name
			}
			issues = append(issues, workflow.Issue{Severity: workflow.SeverityError, Code: workflow.CodeInvalidValue, Path: path(field), Message: err.Error()})
		}
		if IsSchedule(n) {
			sc, err := ParseSchedule(n, def.Settings.Timezone)
			if err != nil {
				paramIssue(err)
				continue
			}
			set.Schedules = append(set.Schedules, sc)
			continue
		}
		if !IsWebhook(n) {
			continue
		}
		wh, err := ParseWebhook(n)
		if err != nil {
			paramIssue(err)
			continue
		}
		if wh.Path != "" {
			key := wh.Method + " " + wh.Path
			if j, dup := routes[key]; dup {
				issues = append(issues, workflow.Issue{Severity: workflow.SeverityError, Code: CodeWebhookDuplicate, Path: path("params.path"),
					Message: fmt.Sprintf("%s %s is also used by nodes[%d]", wh.Method, wh.Path, j)})
				continue
			}
			routes[key] = i
		}
		if !wh.Auth {
			issues = append(issues, workflow.Issue{Severity: workflow.SeverityWarning, Code: CodeWebhookNoAuth, Path: path("credentials.auth"),
				Message: "the webhook accepts requests from anyone; assign an auth credential"})
		}
		set.Webhooks = append(set.Webhooks, wh)
	}
	return set, issues
}

type paramError struct {
	name string
	msg  string
}

func (e *paramError) Error() string { return "parameter " + e.name + ": " + e.msg }

// literal returns a string parameter that must not contain an expression:
// registrations are read without executing anything.
func literal(n workflow.Node, name, def string) (string, error) {
	v, ok := n.Params[name]
	if !ok || v == nil {
		return def, nil
	}
	s, ok := v.(string)
	if !ok {
		return "", &paramError{name, "must be a string"}
	}
	if strings.Contains(s, "{{") {
		return "", &paramError{name, "must be a literal value, not an expression"}
	}
	if s == "" {
		return def, nil
	}
	return s, nil
}

func literalInt(n workflow.Node, name string) (int, error) {
	v, ok := n.Params[name]
	if !ok || v == nil {
		return 0, nil
	}
	var i int64
	var err error
	switch x := v.(type) {
	case interface{ Int64() (int64, error) }: // json.Number
		i, err = x.Int64()
	case float64:
		i = int64(x)
		if float64(i) != x {
			err = errNotInt
		}
	case int:
		i = int64(x)
	default:
		err = errNotInt
	}
	if err != nil || i < 0 || i > 1_000_000 {
		return 0, &paramError{name, "must be an integer between 0 and 1000000"}
	}
	return int(i), nil
}

var errNotInt = errors.New("not an integer")

// ParseWebhook reads the registration of a webhook trigger node.
func ParseWebhook(n workflow.Node) (Webhook, error) {
	wh := Webhook{NodeID: n.ID}
	var err error
	if wh.Method, err = literal(n, "method", "POST"); err != nil {
		return wh, err
	}
	wh.Method = strings.ToUpper(wh.Method)
	if !slices.Contains(Methods, wh.Method) {
		return wh, &paramError{"method", fmt.Sprintf("must be one of %v", Methods)}
	}
	if wh.Path, err = literal(n, "path", ""); err != nil {
		return wh, err
	}
	wh.Path = strings.Trim(wh.Path, "/")
	if wh.Path != "" && !ValidPath(wh.Path) {
		return wh, &paramError{"path", "may contain letters, digits, '.', '_', '~', '-' and '/' between segments (at most 200 characters)"}
	}
	if wh.ResponseMode, err = literal(n, "responseMode", RespondImmediately); err != nil {
		return wh, err
	}
	if !slices.Contains([]string{RespondImmediately, RespondLastNode, RespondNode}, wh.ResponseMode) {
		return wh, &paramError{"responseMode", "must be immediately, lastNode or responseNode"}
	}
	if wh.ResponseData, err = literal(n, "responseData", "firstItem"); err != nil {
		return wh, err
	}
	if wh.ResponseData != "firstItem" && wh.ResponseData != "allItems" {
		return wh, &paramError{"responseData", "must be firstItem or allItems"}
	}
	if wh.DedupHeader, err = literal(n, "dedupHeader", ""); err != nil {
		return wh, err
	}
	if wh.RateLimitPerMinute, err = literalInt(n, "rateLimitPerMinute"); err != nil {
		return wh, err
	}
	_, wh.Auth = n.Credentials["auth"]
	return wh, nil
}

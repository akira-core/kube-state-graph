package promql

import (
	"errors"
	"fmt"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
)

// RenderAlertsPortable is the QAlerts read in its portable PromQL form,
// `last_over_time(ALERTS{…}[w])`, over exactly the selector Render(QAlerts)
// composes. The build issues it once, under the same query name, when the
// alerts store rejects the MetricsQL tlast_over_time read as an invalid query
// (IsBadQuery) — a plain Prometheus. It returns the same series selection; its
// values are the constant 1 rather than a timestamp, so every alert still
// attaches and only its last-seen time is absent.
//
// It is a separate render rather than a Query constant on purpose: the leg,
// its family, its dimensions and its self-metric name are QAlerts'.
func RenderAlertsPortable(window time.Duration, keys LabelKeys, sel Selector) string {
	return fmt.Sprintf(`last_over_time(ALERTS%s[%s])`, selectorBraces(QAlerts, keys, sel), FormatDuration(window))
}

// IsBadQuery reports whether err is the store rejecting the query itself — a
// Prometheus HTTP API `bad_data` error, which is what Prometheus answers for a
// function it does not know — through any number of %w wraps. Transport,
// timeout, server and context errors are not: retrying those with another
// query would only double the cost of a store that is down.
func IsBadQuery(err error) bool {
	var apiErr *v1.Error
	return errors.As(err, &apiErr) && apiErr.Type == v1.ErrBadData
}

// alertsFiringSelector keeps the ALERTS read at alerts that are actually
// firing. It is a request-invariant metric-selection contract of the same
// class as the service-graph sentinel and condition="Ready" — NOT a caller filter: a
// `pending` alert is a threshold crossed for less than its `for:` duration,
// and surfacing it would make the graph flap on every rebuild. The value is
// compiled in; there is no knob.
const alertsFiringSelector = `alertstate="firing"`

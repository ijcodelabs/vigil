package rules

import (
	"fmt"
	"strconv"
	"strings"
)

// An anomaly rule alerts when a value is unusual for this hour of the day
// and day of the week, without a threshold. It is written as `anomaly:`
// in place of `expr:` and turned into an ordinary MetricsQL expression
// when the file is parsed, so the rule runs, backtests and shows on the
// Rules page like any metric rule, and no engine code knows about it.
//
// For every series of the expression, the baseline is the median of its
// values at the same time of the week over the previous weeks (offset 1w,
// 2w, ...), and the spread is the median absolute deviation from it,
// scaled by 1.4826 to read like a standard deviation. The median and the
// MAD rather than the mean and the standard deviation, because one bad
// week (an incident, a holiday) would otherwise move both and hide or
// make the next anomaly.

const (
	DirectionUp   = "up"
	DirectionDown = "down"
	DirectionBoth = "both"

	defaultWeeks       = 4
	maxWeeks           = 12
	defaultSensitivity = 3
	// minSpreadRatio is the smallest spread, as a share of the baseline:
	// a series that was the same every week has a spread of zero, and any
	// change at all would otherwise be an anomaly.
	minSpreadRatio = 0.05
)

// Anomaly is what an anomaly rule says. Zero values take the defaults.
type Anomaly struct {
	// Expr is the PromQL/MetricsQL whose series are watched. Smooth it
	// (a rate over 5m or more, avg_over_time), as one sample a week is
	// compared with the same sample of earlier weeks.
	Expr string `yaml:"expr" json:"expr"`
	// Weeks is how many past weeks make the baseline, 2 to 12; 4 when unset.
	// The metric store has to keep that much.
	Weeks int `yaml:"weeks,omitempty" json:"weeks,omitempty"`
	// Sensitivity is how many spreads away from the baseline is unusual;
	// 3 when unset. Lower alerts more.
	Sensitivity float64 `yaml:"sensitivity,omitempty" json:"sensitivity,omitempty"`
	// Direction is up (only higher than usual), down or both (the default).
	Direction string `yaml:"direction,omitempty" json:"direction,omitempty"`
	// MinSpread is the smallest spread, in the metric's own unit, for
	// series whose weeks were nearly the same.
	MinSpread float64 `yaml:"min_spread,omitempty" json:"min_spread,omitempty"`
	// MinValue, when set, leaves out series where both the value and the
	// baseline are below it: too small to matter.
	MinValue float64 `yaml:"min_value,omitempty" json:"min_value,omitempty"`
}

// Check fills in the defaults and says what is wrong, if anything.
func (a *Anomaly) Check() error {
	a.Expr = strings.TrimSpace(a.Expr)
	if a.Expr == "" {
		return fmt.Errorf("anomaly: expr is required")
	}
	if a.Weeks == 0 {
		a.Weeks = defaultWeeks
	}
	if a.Weeks < 2 || a.Weeks > maxWeeks {
		return fmt.Errorf("anomaly: weeks must be 2 to %d", maxWeeks)
	}
	if a.Sensitivity == 0 {
		a.Sensitivity = defaultSensitivity
	}
	if a.Sensitivity < 0 || a.Sensitivity > 100 {
		return fmt.Errorf("anomaly: sensitivity must be above 0 and at most 100")
	}
	switch a.Direction {
	case "":
		a.Direction = DirectionBoth
	case DirectionUp, DirectionDown, DirectionBoth:
	default:
		return fmt.Errorf("anomaly: direction must be %s, %s or %s", DirectionUp, DirectionDown, DirectionBoth)
	}
	if a.MinSpread < 0 {
		return fmt.Errorf("anomaly: min_spread cannot be negative")
	}
	return nil
}

// minWeeks is how many of the past weeks a series needs before it can be
// unusual: half of them, at least two. A new series has no "usual" yet.
func (a *Anomaly) minWeeks() int { return max(2, (a.Weeks+1)/2) }

// Expression is the MetricsQL the rule runs. Its value is the series'
// current value. Call Check first.
func (a *Anomaly) Expression() string {
	num := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
	var b strings.Builder
	b.WriteString("WITH (\n")
	// The user's expression comes first, so names defined below cannot
	// shadow metric names in it.
	fmt.Fprintf(&b, "  anomaly_value = (%s),\n", a.Expr)
	b.WriteString("  anomaly_weeks = ")
	for w := 1; w <= a.Weeks; w++ {
		if w > 1 {
			b.WriteString("\n    or ")
		}
		fmt.Fprintf(&b, `label_replace((anomaly_value) offset %dw, "anomaly_week", "%d", "", "")`, w, w)
	}
	b.WriteString(",\n")
	b.WriteString("  anomaly_baseline = quantile without (anomaly_week) (0.5, anomaly_weeks),\n")
	b.WriteString("  anomaly_mad = 1.4826 * quantile without (anomaly_week) (0.5, abs(anomaly_weeks - ignoring (anomaly_week) group_left anomaly_baseline)),\n")
	fmt.Fprintf(&b, "  anomaly_floor = %s * abs(anomaly_baseline),\n", num(minSpreadRatio))
	fmt.Fprintf(&b, "  anomaly_spread = clamp_min((anomaly_mad > anomaly_floor) or anomaly_floor, %s)\n", num(a.MinSpread))
	b.WriteString(")\n")
	var dev string
	switch a.Direction {
	case DirectionUp:
		dev = "(anomaly_value - anomaly_baseline)"
	case DirectionDown:
		dev = "(anomaly_baseline - anomaly_value)"
	default:
		dev = "abs(anomaly_value - anomaly_baseline)"
	}
	fmt.Fprintf(&b, "anomaly_value\n  and %s > %s * anomaly_spread\n", dev, num(a.Sensitivity))
	fmt.Fprintf(&b, "  and count without (anomaly_week) (anomaly_weeks) >= %d", a.minWeeks())
	if a.MinValue != 0 {
		fmt.Fprintf(&b, "\n  and (anomaly_value >= %s or anomaly_baseline >= %s)", num(a.MinValue), num(a.MinValue))
	}
	return b.String()
}

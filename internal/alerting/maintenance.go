package alerting

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/prometheus/alertmanager/silence"
	pb "github.com/prometheus/alertmanager/silence/silencepb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Silences made by the server itself, for maintenance windows: the same
// silences a person makes under Alerts > Silences, so notifications are
// held back, incidents are marked silenced and the contacts are told.

var matcherRe = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*(=~|!~|!=|=)\s*"?(.*?)"?\s*$`)

// ParseMatchers reads matchers written one per line as in the silence
// form: label=value, label!=value, label=~regex, label!~regex.
func ParseMatchers(lines []string) ([]*pb.Matcher, error) {
	var out []*pb.Matcher
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := matcherRe.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("cannot read %q: write label=value, label!=value, label=~regex or label!~regex", line)
		}
		t := map[string]pb.Matcher_Type{"=": pb.Matcher_EQUAL, "!=": pb.Matcher_NOT_EQUAL, "=~": pb.Matcher_REGEXP,
			"!~": pb.Matcher_NOT_REGEXP}[m[2]]
		if t == pb.Matcher_REGEXP || t == pb.Matcher_NOT_REGEXP {
			if _, err := regexp.Compile("^(?:" + m[3] + ")$"); err != nil {
				return nil, fmt.Errorf("%q: %v", line, err)
			}
		}
		out = append(out, &pb.Matcher{Type: t, Name: m[1], Pattern: m[3]})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one matcher is needed, otherwise every alert would be silenced")
	}
	return out, nil
}

// SetSilence makes a silence, or with id changes one that is still active
// or pending. It returns the silence's id, which is new when the old one
// could not be changed in place (Alertmanager then expires it).
func (a *Alertmanager) SetSilence(ctx context.Context, id string, matchers []*pb.Matcher, start, end time.Time, by, comment string) (string, error) {
	sil := &pb.Silence{Id: id, MatcherSets: []*pb.MatcherSet{{Matchers: matchers}}, StartsAt: timestamppb.New(start),
		EndsAt: timestamppb.New(end), CreatedBy: by, Comment: comment}
	if err := a.silences.Set(ctx, sil); err != nil {
		if id == "" {
			return "", err
		}
		// Gone (expired and pruned): make a new one.
		sil.Id = ""
		if err := a.silences.Set(ctx, sil); err != nil {
			return "", err
		}
	}
	return sil.Id, nil
}

// SilenceActive says whether the silence with id is in effect.
func (a *Alertmanager) SilenceActive(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	s, err := a.silences.QueryOne(ctx, silence.QIDs(id))
	return err == nil && s != nil && !s.EndsAt.AsTime().Before(time.Now()) && !s.StartsAt.AsTime().After(time.Now())
}

// ExpireSilence ends a silence now; one already ended or gone is fine.
func (a *Alertmanager) ExpireSilence(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	err := a.silences.Expire(ctx, id)
	if err != nil && (strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "already expired")) {
		return nil
	}
	return err
}

// Matches says whether every matcher matches the labels.
func Matches(ms []*pb.Matcher, l map[string]string) bool {
	for _, m := range ms {
		v := l[m.Name]
		switch m.Type {
		case pb.Matcher_EQUAL:
			if v != m.Pattern {
				return false
			}
		case pb.Matcher_NOT_EQUAL:
			if v == m.Pattern {
				return false
			}
		case pb.Matcher_REGEXP, pb.Matcher_NOT_REGEXP:
			re, err := regexp.Compile("^(?:" + m.Pattern + ")$")
			if err != nil || re.MatchString(v) != (m.Type == pb.Matcher_REGEXP) {
				return false
			}
		}
	}
	return true
}

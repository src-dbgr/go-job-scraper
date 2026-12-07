package services

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// SkillMoverWindows are the two posting-date windows GetDevSkillMovers compares. Each
// window is [From, To): From inclusive, To exclusive.
type SkillMoverWindows struct {
	EarlyFrom, EarlyTo time.Time
	LateFrom, LateTo   time.Time
}

// Window length in months for GET /stats/dev/skill-movers; part of the API contract.
const (
	DefaultSkillMoverMonths = 6
	MaxSkillMoverMonths     = 36
)

// minSkillMoverJobs is the number of Dev jobs a window needs for stable shares; below it
// the result is flagged lowConfidence.
const minSkillMoverJobs = 80

// GetDevSkillMovers compares whitelist skill shares between an early and a late window.
// A skill's direction is "unknown" if either window holds no Dev job at all: a share
// against an empty base says nothing about a trend.
func (s *DevTrendsService) GetDevSkillMovers(ctx context.Context, w SkillMoverWindows) ([]bson.M, error) {
	sharesA, countsA, totalA, err := s.skillWindowStats(ctx, w.EarlyFrom, w.EarlyTo)
	if err != nil {
		return nil, err
	}
	sharesB, countsB, totalB, err := s.skillWindowStats(ctx, w.LateFrom, w.LateTo)
	if err != nil {
		return nil, err
	}
	return skillMoverRows(w, sharesA, countsA, totalA, sharesB, countsB, totalB), nil
}

func skillMoverRows(
	w SkillMoverWindows,
	sharesA map[string]float64, countsA map[string]int, totalA int,
	sharesB map[string]float64, countsB map[string]int, totalB int,
) []bson.M {
	lowConfidence := totalA < minSkillMoverJobs || totalB < minSkillMoverJobs
	var thin []string
	if totalA < minSkillMoverJobs {
		thin = append(thin, fmt.Sprintf("early window only %d Dev jobs", totalA))
	}
	if totalB < minSkillMoverJobs {
		thin = append(thin, fmt.Sprintf("late window only %d Dev jobs", totalB))
	}
	note := ""
	if lowConfidence {
		note = fmt.Sprintf("%s (need ≥%d for stable shares)", strings.Join(thin, ", "), minSkillMoverJobs)
	}
	windowEarly := windowLabel(w.EarlyFrom, w.EarlyTo)
	windowLate := windowLabel(w.LateFrom, w.LateTo)

	skills := map[string]struct{}{}
	for sk := range countsA {
		skills[sk] = struct{}{}
	}
	for sk := range countsB {
		skills[sk] = struct{}{}
	}

	out := make([]bson.M, 0, len(skills))
	for sk := range skills {
		// skip skills absent in both windows
		if countsA[sk] == 0 && countsB[sk] == 0 {
			continue
		}
		var shareEarly, shareLate, deltaPp interface{}
		direction := "unknown"
		if totalA > 0 {
			shareEarly = round1(sharesA[sk])
		}
		if totalB > 0 {
			shareLate = round1(sharesB[sk])
		}
		if totalA > 0 && totalB > 0 {
			delta := sharesB[sk] - sharesA[sk]
			deltaPp = round1(delta)
			switch {
			case delta >= 0.5:
				direction = "rising"
			case delta <= -0.5:
				direction = "falling"
			default:
				direction = "flat"
			}
		}
		out = append(out, bson.M{
			"skill":         sk,
			"shareEarly":    shareEarly,
			"shareLate":     shareLate,
			"deltaPp":       deltaPp,
			"direction":     direction,
			"countEarly":    countsA[sk],
			"countLate":     countsB[sk],
			"totalEarly":    totalA,
			"totalLate":     totalB,
			"lowConfidence": lowConfidence,
			"note":          note,
			"windowEarly":   windowEarly,
			"windowLate":    windowLate,
		})
	}

	// Largest delta first; rows without a delta last, then by skill for a stable order.
	sort.Slice(out, func(i, j int) bool {
		di, iok := out[i]["deltaPp"].(float64)
		dj, jok := out[j]["deltaPp"].(float64)
		if iok != jok {
			return iok
		}
		if di != dj {
			return di > dj
		}
		si, _ := out[i]["skill"].(string)
		sj, _ := out[j]["skill"].(string)
		return si < sj
	})
	return out
}

// windowLabel renders [from, to) as "from..last day", both YYYY-MM-DD.
func windowLabel(from, to time.Time) string {
	return fmt.Sprintf("%s..%s", from.Format("2006-01-02"), to.AddDate(0, 0, -1).Format("2006-01-02"))
}

func (s *DevTrendsService) skillWindowStats(ctx context.Context, from, to time.Time) (map[string]float64, map[string]int, int, error) {
	raw, err := s.aggregate(ctx, heavyQueryTimeout, skillWindowPipeline(from, to))
	if err != nil || len(raw) == 0 {
		return nil, nil, 0, err
	}

	total := 0
	if arr, ok := raw[0]["total"].(bson.A); ok && len(arr) > 0 {
		if m, ok := arr[0].(bson.M); ok {
			total = toInt(m["n"])
		}
	}

	counts := map[string]int{}
	shares := map[string]float64{}
	if arr, ok := raw[0]["skills"].(bson.A); ok {
		for _, item := range arr {
			m, ok := item.(bson.M)
			if !ok {
				continue
			}
			sk, _ := m["_id"].(string)
			c := toInt(m["count"])
			counts[sk] = c
			if total > 0 {
				shares[sk] = float64(c) / float64(total) * 100
			}
		}
	}
	return shares, counts, total, nil
}

func skillWindowPipeline(from, to time.Time) mongo.Pipeline {
	skills := bson.A{}
	for _, stage := range whitelistedSkillStages("mustSkills", "skill") {
		skills = append(skills, stage)
	}
	skills = append(skills, groupCount("$skill"))
	return mongo.Pipeline{
		{{Key: "$match", Value: postingWindowMatch(from, to)}},
		{{Key: "$facet", Value: bson.D{
			{Key: "total", Value: bson.A{
				bson.D{{Key: "$count", Value: "n"}},
			}},
			{Key: "skills", Value: skills},
		}}},
	}
}

// ParseSkillMoverWindows reads the windows of GET /stats/dev/skill-movers from the query.
//
// Either give all of fromA, toA, fromB, toB (YYYY-MM-DD; from inclusive, to exclusive) or
// months=N (1..MaxSkillMoverMonths, default DefaultSkillMoverMonths): the late window is
// the last N months up to and including the day of now (UTC), the early window the N
// months before it.
func ParseSkillMoverWindows(q url.Values, now time.Time) (SkillMoverWindows, error) {
	var w SkillMoverWindows
	dates := []struct {
		key string
		dst *time.Time
	}{
		{"fromA", &w.EarlyFrom}, {"toA", &w.EarlyTo}, {"fromB", &w.LateFrom}, {"toB", &w.LateTo},
	}
	given := 0
	for _, d := range dates {
		v := q.Get(d.key)
		if v == "" {
			continue
		}
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			return w, fmt.Errorf("%s must be a date YYYY-MM-DD", d.key)
		}
		*d.dst = t
		given++
	}
	_, hasMonths := q["months"]

	switch {
	case given == len(dates) && hasMonths:
		return w, fmt.Errorf("use either months or fromA, toA, fromB, toB, not both")
	case given == len(dates):
		if !w.EarlyFrom.Before(w.EarlyTo) || !w.LateFrom.Before(w.LateTo) {
			return w, fmt.Errorf("fromA must be before toA and fromB before toB")
		}
		return w, nil
	case given > 0:
		return w, fmt.Errorf("give all of fromA, toA, fromB, toB or none")
	}

	months := DefaultSkillMoverMonths
	if hasMonths {
		n, err := strconv.Atoi(q.Get("months"))
		if err != nil || n < 1 || n > MaxSkillMoverMonths {
			return w, fmt.Errorf("months must be an integer between 1 and %d", MaxSkillMoverMonths)
		}
		months = n
	}
	now = now.UTC()
	w.LateTo = time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	w.LateFrom = w.LateTo.AddDate(0, -months, 0)
	w.EarlyTo = w.LateFrom
	w.EarlyFrom = w.EarlyTo.AddDate(0, -months, 0)
	return w, nil
}

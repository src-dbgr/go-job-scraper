package services

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"

	"job-scraper/internal/models"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var architectCategories = []string{
	"SOFTWARE_ARCHITECT",
	"CLOUD_SOLUTIONS_ARCHITECT",
}

var trendRoleCategories = []string{
	"SOFTWARE_DEVELOPER",
	"SOFTWARE_ARCHITECT",
	"FULLSTACK_DEVELOPER",
	"BACKEND_DEVELOPER",
	"FRONTEND_DEVELOPER",
	"DEVOPS_ENGINEER",
	"DATA_ENGINEER",
	"DATA_SCIENTIST",
	"QA_ENGINEER",
}

func seniorTitleRegex() primitive.Regex {
	return primitive.Regex{Pattern: `senior|lead|principal|staff|architect`, Options: "i"}
}

func (s *JobStatisticsService) cohortMatch(cohort string) (bson.D, error) {
	switch strings.ToLower(strings.TrimSpace(cohort)) {
	case "architect":
		return bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: architectCategories}}}}, nil
	case "senior":
		return bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "title", Value: seniorTitleRegex()}},
				bson.D{{Key: "yearsOfExperience", Value: bson.D{{Key: "$gte", Value: 5}}}},
			}},
		}, nil
	case "dev", "all", "":
		return s.devCategoryMatch(), nil
	default:
		return nil, fmt.Errorf("unknown cohort %q (use architect|senior|dev)", cohort)
	}
}

// GetDevSkillShareByMonth returns monthly whitelist skill shares among Dev jobs.
func (s *JobStatisticsService) GetDevSkillShareByMonth() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "month", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m"},
				{Key: "date", Value: "$postingDate"},
			}}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "month", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "totals", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: "$month"},
					{Key: "totalJobs", Value: bson.D{{Key: "$sum", Value: 1}}},
				}}},
			}},
			{Key: "skills", Value: bson.A{
				bson.D{{Key: "$unwind", Value: "$mustSkills"}},
				bson.D{{Key: "$addFields", Value: bson.D{
					{Key: "skill", Value: bson.D{{Key: "$toLower", Value: "$mustSkills"}}},
				}}},
				bson.D{{Key: "$match", Value: bson.D{
					{Key: "skill", Value: bson.D{{Key: "$in", Value: models.TechSkillWhitelistNorm}}},
				}}},
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: bson.D{
						{Key: "month", Value: "$month"},
						{Key: "skill", Value: "$skill"},
					}},
					{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
				}}},
			}},
		}}},
	}

	raw, err := s.aggregateResults(ctx, pipeline)
	if err != nil || len(raw) == 0 {
		return raw, err
	}

	totals := map[string]int{}
	if arr, ok := raw[0]["totals"].(bson.A); ok {
		for _, item := range arr {
			m, ok := item.(bson.M)
			if !ok {
				continue
			}
			month, _ := m["_id"].(string)
			totals[month] = toInt(m["totalJobs"])
		}
	}

	out := []bson.M{}
	if arr, ok := raw[0]["skills"].(bson.A); ok {
		for _, item := range arr {
			m, ok := item.(bson.M)
			if !ok {
				continue
			}
			id, _ := m["_id"].(bson.M)
			month, _ := id["month"].(string)
			skill, _ := id["skill"].(string)
			count := toInt(m["count"])
			total := totals[month]
			share := 0.0
			if total > 0 {
				share = float64(count) / float64(total) * 100
			}
			out = append(out, bson.M{
				"month":     month,
				"skill":     skill,
				"count":     count,
				"totalJobs": total,
				"sharePct":  math.Round(share*10) / 10,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		mi, _ := out[i]["month"].(string)
		mj, _ := out[j]["month"].(string)
		if mi == mj {
			si, _ := out[i]["skill"].(string)
			sj, _ := out[j]["skill"].(string)
			return si < sj
		}
		return mi < mj
	})
	return out, nil
}

// GetDevSkillShareForSkill returns monthly share series for one whitelist skill.
func (s *JobStatisticsService) GetDevSkillShareForSkill(skill string) ([]bson.M, error) {
	skill = strings.ToLower(strings.TrimSpace(skill))
	all, err := s.GetDevSkillShareByMonth()
	if err != nil {
		return nil, err
	}
	out := make([]bson.M, 0)
	for _, row := range all {
		if sName, _ := row["skill"].(string); sName == skill {
			out = append(out, bson.M{
				"month":     row["month"],
				"sharePct":  row["sharePct"],
				"count":     row["count"],
				"totalJobs": row["totalJobs"],
			})
		}
	}
	return out, nil
}

// GetDevSkillMovers compares skill shares between two posting-date windows.
// Defaults: dense 2024 H2 (May–Nov) vs 2026-to-date (Jun→now). 2025 is empty in DB.
func (s *JobStatisticsService) GetDevSkillMovers(fromA, toA, fromB, toB time.Time) ([]bson.M, error) {
	if fromA.IsZero() || toA.IsZero() || fromB.IsZero() || toB.IsZero() {
		fromA = time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)
		toA = time.Date(2024, 12, 1, 0, 0, 0, 0, time.UTC)
		fromB = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		toB = time.Now().UTC().Add(24 * time.Hour)
	}

	sharesA, countsA, totalA, err := s.skillWindowStats(fromA, toA)
	if err != nil {
		return nil, err
	}
	sharesB, countsB, totalB, err := s.skillWindowStats(fromB, toB)
	if err != nil {
		return nil, err
	}

	// Late window is still thin until software-focused scrapes catch up.
	const minLateJobs = 80
	lowConfidence := totalB < minLateJobs

	skills := map[string]struct{}{}
	for _, sk := range models.TechSkillWhitelistNorm {
		skills[sk] = struct{}{}
	}
	for sk := range sharesA {
		skills[sk] = struct{}{}
	}
	for sk := range sharesB {
		skills[sk] = struct{}{}
	}

	out := make([]bson.M, 0, len(skills))
	for sk := range skills {
		sa := sharesA[sk]
		sb := sharesB[sk]
		// skip skills absent in both windows
		if countsA[sk] == 0 && countsB[sk] == 0 {
			continue
		}
		delta := sb - sa
		direction := "flat"
		if delta >= 0.5 {
			direction = "rising"
		} else if delta <= -0.5 {
			direction = "falling"
		}
		note := ""
		if lowConfidence {
			note = fmt.Sprintf("late window only %d Dev jobs (need ≥%d for stable shares)", totalB, minLateJobs)
		}
		out = append(out, bson.M{
			"skill":         sk,
			"shareEarly":    math.Round(sa*10) / 10,
			"shareLate":     math.Round(sb*10) / 10,
			"deltaPp":       math.Round(delta*10) / 10,
			"direction":     direction,
			"countEarly":    countsA[sk],
			"countLate":     countsB[sk],
			"totalEarly":    totalA,
			"totalLate":     totalB,
			"lowConfidence": lowConfidence,
			"note":          note,
			"windowEarly":   fmt.Sprintf("%s..%s", fromA.Format("2006-01"), toA.AddDate(0, 0, -1).Format("2006-01")),
			"windowLate":    fmt.Sprintf("%s..%s", fromB.Format("2006-01"), toB.Format("2006-01-02")),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		di, _ := out[i]["deltaPp"].(float64)
		dj, _ := out[j]["deltaPp"].(float64)
		return di > dj
	})
	return out, nil
}

func (s *JobStatisticsService) skillWindowStats(from, to time.Time) (map[string]float64, map[string]int, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "postingDate", Value: bson.D{
				{Key: "$gte", Value: from},
				{Key: "$lt", Value: to},
			}},
		}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "total", Value: bson.A{
				bson.D{{Key: "$count", Value: "n"}},
			}},
			{Key: "skills", Value: bson.A{
				bson.D{{Key: "$unwind", Value: "$mustSkills"}},
				bson.D{{Key: "$addFields", Value: bson.D{
					{Key: "skill", Value: bson.D{{Key: "$toLower", Value: "$mustSkills"}}},
				}}},
				bson.D{{Key: "$match", Value: bson.D{
					{Key: "skill", Value: bson.D{{Key: "$in", Value: models.TechSkillWhitelistNorm}}},
				}}},
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: "$skill"},
					{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
				}}},
			}},
		}}},
	}

	raw, err := s.aggregateResults(ctx, pipeline)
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

func (s *JobStatisticsService) GetDevRoleShareByMonth() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: trendRoleCategories}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "month", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m"},
				{Key: "date", Value: "$postingDate"},
			}}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "month", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$match", Value: bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: trendRoleCategories}}}}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "totals", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: "$month"},
					{Key: "total", Value: bson.D{{Key: "$sum", Value: 1}}},
				}}},
			}},
			{Key: "roles", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: bson.D{
						{Key: "month", Value: "$month"},
						{Key: "category", Value: "$jobCategories"},
					}},
					{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
				}}},
			}},
		}}},
	}

	raw, err := s.aggregateResults(ctx, pipeline)
	if err != nil || len(raw) == 0 {
		return raw, err
	}

	totals := map[string]int{}
	if arr, ok := raw[0]["totals"].(bson.A); ok {
		for _, item := range arr {
			m, ok := item.(bson.M)
			if !ok {
				continue
			}
			month, _ := m["_id"].(string)
			totals[month] = toInt(m["total"])
		}
	}

	out := []bson.M{}
	if arr, ok := raw[0]["roles"].(bson.A); ok {
		for _, item := range arr {
			m, ok := item.(bson.M)
			if !ok {
				continue
			}
			id, _ := m["_id"].(bson.M)
			month, _ := id["month"].(string)
			cat, _ := id["category"].(string)
			count := toInt(m["count"])
			total := totals[month]
			share := 0.0
			if total > 0 {
				share = float64(count) / float64(total) * 100
			}
			out = append(out, bson.M{
				"month":    month,
				"category": cat,
				"count":    count,
				"sharePct": math.Round(share*10) / 10,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		mi, _ := out[i]["month"].(string)
		mj, _ := out[j]["month"].(string)
		if mi == mj {
			ci, _ := out[i]["category"].(string)
			cj, _ := out[j]["category"].(string)
			return ci < cj
		}
		return mi < mj
	})
	return out, nil
}

func (s *JobStatisticsService) GetDevRemoteShareByMonth() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "month", Value: bson.D{{Key: "$dateToString", Value: bson.D{
					{Key: "format", Value: "%Y-%m"},
					{Key: "date", Value: "$postingDate"},
				}}}},
				{Key: "remote", Value: "$remote"},
			}},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "_id.month", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
	}

	raw, err := s.aggregateResults(ctx, pipeline)
	if err != nil {
		return nil, err
	}

	type agg struct{ remote, onsite int }
	byMonth := map[string]*agg{}
	for _, row := range raw {
		id, _ := row["_id"].(bson.M)
		month, _ := id["month"].(string)
		remote, _ := id["remote"].(bool)
		c := toInt(row["count"])
		if byMonth[month] == nil {
			byMonth[month] = &agg{}
		}
		if remote {
			byMonth[month].remote += c
		} else {
			byMonth[month].onsite += c
		}
	}

	months := make([]string, 0, len(byMonth))
	for m := range byMonth {
		months = append(months, m)
	}
	sort.Strings(months)

	out := make([]bson.M, 0, len(months))
	for _, month := range months {
		a := byMonth[month]
		total := a.remote + a.onsite
		pct := 0.0
		if total > 0 {
			pct = float64(a.remote) / float64(total) * 100
		}
		out = append(out, bson.M{
			"month":     month,
			"remote":    a.remote,
			"onsite":    a.onsite,
			"total":     total,
			"remotePct": math.Round(pct*10) / 10,
		})
	}
	return out, nil
}

func (s *JobStatisticsService) GetDevContractShareByMonth() ([]bson.M, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "month", Value: bson.D{{Key: "$dateToString", Value: bson.D{
				{Key: "format", Value: "%Y-%m"},
				{Key: "date", Value: "$postingDate"},
			}}}},
			{Key: "isContract", Value: bson.D{{Key: "$regexMatch", Value: bson.D{
				{Key: "input", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$employmentType", ""}}}},
				{Key: "regex", Value: `contract|freelance|contractor|befristet`},
				{Key: "options", Value: "i"},
			}}}},
		}}},
		{{Key: "$match", Value: bson.D{{Key: "month", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$month"},
			{Key: "total", Value: bson.D{{Key: "$sum", Value: 1}}},
			{Key: "contract", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{"$isContract", 1, 0}}}}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
	}

	raw, err := s.aggregateResults(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	out := make([]bson.M, 0, len(raw))
	for _, row := range raw {
		total := toInt(row["total"])
		contract := toInt(row["contract"])
		pct := 0.0
		if total > 0 {
			pct = float64(contract) / float64(total) * 100
		}
		month, _ := row["_id"].(string)
		out = append(out, bson.M{
			"month":       month,
			"total":       total,
			"contract":    contract,
			"contractPct": math.Round(pct*10) / 10,
		})
	}
	return out, nil
}

func (s *JobStatisticsService) GetDevCohortTopSkills(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$unwind", Value: "$mustSkills"}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "skill", Value: bson.D{{Key: "$toLower", Value: "$mustSkills"}}},
		}}},
		{{Key: "$match", Value: bson.D{
			{Key: "skill", Value: bson.D{{Key: "$in", Value: models.TechSkillWhitelistNorm}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$skill"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 25}},
		{{Key: "$project", Value: bson.D{
			{Key: "skill", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevCohortRemote(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$remote"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "workType", Value: bson.D{{Key: "$cond", Value: bson.D{
				{Key: "if", Value: bson.D{{Key: "$eq", Value: bson.A{"$_id", true}}}},
				{Key: "then", Value: "Remote"},
				{Key: "else", Value: "On-site"},
			}}}},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevCohortLanguages(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$unwind", Value: "$languages"}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$languages"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 20}},
		{{Key: "$project", Value: bson.D{
			{Key: "language", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevCohortMetros(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$addFields", Value: bson.D{{Key: "metro", Value: metroExpr()}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$metro"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "metro", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevCohortEmployers(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$company"},
			{Key: "numberOfPostings", Value: bson.D{{Key: "$sum", Value: 1}}},
			{Key: "mostRecentPost", Value: bson.D{{Key: "$max", Value: "$postingDate"}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "numberOfPostings", Value: -1}}}},
		{{Key: "$limit", Value: 30}},
		{{Key: "$project", Value: bson.D{
			{Key: "companyName", Value: "$_id"},
			{Key: "numberOfPostings", Value: 1},
			{Key: "mostRecentPost", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevCohortEmploymentTypes(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$employmentType"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "count", Value: -1}}}},
		{{Key: "$limit", Value: 15}},
		{{Key: "$project", Value: bson.D{
			{Key: "employmentType", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevCohortExperience(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Only yearsOfExperience > 0 — 0 is usually LLM "unknown", not junior.
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$match", Value: knownPositive("yearsOfExperience")}},
		{{Key: "$project", Value: bson.D{
			{Key: "bucket", Value: bson.D{{Key: "$switch", Value: bson.D{
				{Key: "branches", Value: bson.A{
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 2}}}}, {Key: "then", Value: "1-2y"}},
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 4}}}}, {Key: "then", Value: "3-4y"}},
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 7}}}}, {Key: "then", Value: "5-7y"}},
					bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$yearsOfExperience", 10}}}}, {Key: "then", Value: "8-10y"}},
				}},
				{Key: "default", Value: "11y+"},
			}}}},
		}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$bucket"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$project", Value: bson.D{
			{Key: "bucket", Value: "$_id"},
			{Key: "count", Value: 1},
			{Key: "_id", Value: 0},
		}}},
	}
	return s.aggregateResults(ctx, pipeline)
}

func (s *JobStatisticsService) GetDevCohortSummary(cohort string) ([]bson.M, error) {
	match, err := s.cohortMatch(cohort)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$facet", Value: bson.D{
			{Key: "total", Value: bson.A{bson.D{{Key: "$count", Value: "n"}}}},
			{Key: "remote", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "remote", Value: true}}}},
				bson.D{{Key: "$count", Value: "n"}},
			}},
			{Key: "contract", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "employmentType", Value: primitive.Regex{
					Pattern: `contract|freelance|contractor|befristet`, Options: "i",
				}}}}},
				bson.D{{Key: "$count", Value: "n"}},
			}},
			{Key: "exp", Value: bson.A{
				bson.D{{Key: "$match", Value: knownPositive("yearsOfExperience")}},
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: nil},
					{Key: "avg", Value: bson.D{{Key: "$avg", Value: "$yearsOfExperience"}}},
					{Key: "n", Value: bson.D{{Key: "$sum", Value: 1}}},
				}}},
			}},
		}}},
	}

	raw, err := s.aggregateResults(ctx, pipeline)
	if err != nil || len(raw) == 0 {
		return nil, err
	}

	facetCount := func(key string) int {
		arr, _ := raw[0][key].(bson.A)
		if len(arr) == 0 {
			return 0
		}
		m, _ := arr[0].(bson.M)
		return toInt(m["n"])
	}

	total := facetCount("total")
	remote := facetCount("remote")
	contract := facetCount("contract")
	// Without a single known yearsOfExperience the average is unknown (null), not 0.
	var avgExp interface{}
	expN := 0
	if arr, ok := raw[0]["exp"].(bson.A); ok && len(arr) > 0 {
		if m, ok := arr[0].(bson.M); ok {
			expN = toInt(m["n"])
			if v, ok := toFloat(m["avg"]); ok && expN > 0 {
				avgExp = math.Round(v*10) / 10
			}
		}
	}

	remotePct, contractPct := 0.0, 0.0
	if total > 0 {
		remotePct = float64(remote) / float64(total) * 100
		contractPct = float64(contract) / float64(total) * 100
	}

	return []bson.M{
		{"metric": "jobs", "value": total},
		{"metric": "remotePct", "value": math.Round(remotePct*10) / 10},
		{"metric": "contractPct", "value": math.Round(contractPct*10) / 10},
		{"metric": "avgExperienceYears", "value": avgExp},
		{"metric": "experienceSampleSize", "value": expN},
	}, nil
}

// ParseSkillMoverWindows reads optional YYYY-MM-DD query params.
func ParseSkillMoverWindows(q url.Values) (fromA, toA, fromB, toB time.Time, err error) {
	parse := func(key string) (time.Time, error) {
		v := q.Get(key)
		if v == "" {
			return time.Time{}, nil
		}
		return time.Parse("2006-01-02", v)
	}
	if fromA, err = parse("fromA"); err != nil {
		return
	}
	if toA, err = parse("toA"); err != nil {
		return
	}
	if fromB, err = parse("fromB"); err != nil {
		return
	}
	if toB, err = parse("toB"); err != nil {
		return
	}
	return
}

func toInt(v interface{}) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func toFloat(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

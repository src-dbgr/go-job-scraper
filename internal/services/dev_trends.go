package services

import (
	"context"
	"sort"
	"strings"

	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// DevTrendsService serves trends over Dev jobs: monthly shares, skill movers between two
// windows (dev_skill_movers.go) and cohort views (dev_cohorts.go).
type DevTrendsService struct {
	aggregator
}

func NewDevTrendsService(st storage.Storage) *DevTrendsService {
	return &DevTrendsService{aggregator{storage: st}}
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

// addMonthStage adds the field month (YYYY-MM of postingDate).
func addMonthStage() bson.D {
	return bson.D{{Key: "$addFields", Value: bson.D{
		{Key: "month", Value: postingDateString(monthFormat)},
	}}}
}

// facetRows returns the documents of facet key in the single result of a $facet stage.
func facetRows(raw []bson.M, key string) []bson.M {
	arr, _ := raw[0][key].(bson.A)
	rows := make([]bson.M, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(bson.M); ok {
			rows = append(rows, m)
		}
	}
	return rows
}

// monthTotals maps month (_id) to the count in field for the rows of a totals facet.
func monthTotals(rows []bson.M, field string) map[string]int {
	totals := map[string]int{}
	for _, m := range rows {
		month, _ := m["_id"].(string)
		totals[month] = toInt(m[field])
	}
	return totals
}

// sortByMonthThen sorts rows by month, then by the string field key.
func sortByMonthThen(rows []bson.M, key string) {
	sort.Slice(rows, func(i, j int) bool {
		mi, _ := rows[i]["month"].(string)
		mj, _ := rows[j]["month"].(string)
		if mi == mj {
			ki, _ := rows[i][key].(string)
			kj, _ := rows[j][key].(string)
			return ki < kj
		}
		return mi < mj
	})
}

// GetDevSkillShareByMonth returns monthly whitelist skill shares among Dev jobs.
func (s *DevTrendsService) GetDevSkillShareByMonth(ctx context.Context) ([]bson.M, error) {
	skills := bson.A{}
	for _, stage := range whitelistedSkillStages("mustSkills", "skill") {
		skills = append(skills, stage)
	}
	skills = append(skills, groupCount(bson.D{
		{Key: "month", Value: "$month"},
		{Key: "skill", Value: "$skill"},
	}))
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: datedDevMatch()}},
		addMonthStage(),
		{{Key: "$match", Value: notNull("month")}},
		{{Key: "$facet", Value: bson.D{
			{Key: "totals", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: "$month"},
					{Key: "totalJobs", Value: sumOne()},
				}}},
			}},
			{Key: "skills", Value: skills},
		}}},
	}

	raw, err := s.aggregate(ctx, trendQueryTimeout, pipeline)
	if err != nil || len(raw) == 0 {
		return raw, err
	}

	totals := monthTotals(facetRows(raw, "totals"), "totalJobs")
	out := []bson.M{}
	for _, m := range facetRows(raw, "skills") {
		id, _ := m["_id"].(bson.M)
		month, _ := id["month"].(string)
		skill, _ := id["skill"].(string)
		count := toInt(m["count"])
		total := totals[month]
		out = append(out, bson.M{
			"month":     month,
			"skill":     skill,
			"count":     count,
			"totalJobs": total,
			"sharePct":  sharePct(count, total),
		})
	}
	sortByMonthThen(out, "skill")
	return out, nil
}

// GetDevSkillShareForSkill returns monthly share series for one whitelist skill.
func (s *DevTrendsService) GetDevSkillShareForSkill(ctx context.Context, skill string) ([]bson.M, error) {
	skill = strings.ToLower(strings.TrimSpace(skill))
	all, err := s.GetDevSkillShareByMonth(ctx)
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

func (s *DevTrendsService) GetDevRoleShareByMonth(ctx context.Context) ([]bson.M, error) {
	roleMatch := bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: trendRoleCategories}}}}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: trendRoleCategories}}},
			{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
		}}},
		addMonthStage(),
		{{Key: "$match", Value: notNull("month")}},
		{{Key: "$unwind", Value: "$jobCategories"}},
		{{Key: "$match", Value: roleMatch}},
		{{Key: "$facet", Value: bson.D{
			{Key: "totals", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{
					{Key: "_id", Value: "$month"},
					{Key: "total", Value: sumOne()},
				}}},
			}},
			{Key: "roles", Value: bson.A{
				groupCount(bson.D{
					{Key: "month", Value: "$month"},
					{Key: "category", Value: "$jobCategories"},
				}),
			}},
		}}},
	}

	raw, err := s.aggregate(ctx, heavyQueryTimeout, pipeline)
	if err != nil || len(raw) == 0 {
		return raw, err
	}

	totals := monthTotals(facetRows(raw, "totals"), "total")
	out := []bson.M{}
	for _, m := range facetRows(raw, "roles") {
		id, _ := m["_id"].(bson.M)
		month, _ := id["month"].(string)
		cat, _ := id["category"].(string)
		count := toInt(m["count"])
		out = append(out, bson.M{
			"month":    month,
			"category": cat,
			"count":    count,
			"sharePct": sharePct(count, totals[month]),
		})
	}
	sortByMonthThen(out, "category")
	return out, nil
}

func (s *DevTrendsService) GetDevRemoteShareByMonth(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: datedDevMatch()}},
		groupCount(bson.D{
			{Key: "month", Value: postingDateString(monthFormat)},
			{Key: "remote", Value: "$remote"},
		}),
		{{Key: "$match", Value: notNull("_id.month")}},
	}

	raw, err := s.aggregate(ctx, heavyQueryTimeout, pipeline)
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
		out = append(out, bson.M{
			"month":     month,
			"remote":    a.remote,
			"onsite":    a.onsite,
			"total":     total,
			"remotePct": sharePct(a.remote, total),
		})
	}
	return out, nil
}

func (s *DevTrendsService) GetDevContractShareByMonth(ctx context.Context) ([]bson.M, error) {
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: datedDevMatch()}},
		{{Key: "$addFields", Value: bson.D{
			{Key: "month", Value: postingDateString(monthFormat)},
			{Key: "isContract", Value: bson.D{{Key: "$regexMatch", Value: bson.D{
				{Key: "input", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$employmentType", ""}}}},
				{Key: "regex", Value: contractPattern},
				{Key: "options", Value: "i"},
			}}}},
		}}},
		{{Key: "$match", Value: notNull("month")}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$month"},
			{Key: "total", Value: sumOne()},
			{Key: "contract", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{"$isContract", 1, 0}}}}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
	}

	raw, err := s.aggregate(ctx, heavyQueryTimeout, pipeline)
	if err != nil {
		return nil, err
	}
	out := make([]bson.M, 0, len(raw))
	for _, row := range raw {
		total := toInt(row["total"])
		contract := toInt(row["contract"])
		month, _ := row["_id"].(string)
		out = append(out, bson.M{
			"month":       month,
			"total":       total,
			"contract":    contract,
			"contractPct": sharePct(contract, total),
		})
	}
	return out, nil
}

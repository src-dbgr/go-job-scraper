package services

import (
	"context"
	"math"
	"sort"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// Salary statistics over the structured salary (salaryMin/salaryMax, gross per year,
// see models.Job). Only the histograms leave MongoDB, never one row per job.

const (
	// MinSalaryGroupSize is the smallest number of jobs a salary band is shown for, and
	// MinSalaryGroupCompanies the smallest number of different companies (by name,
	// case-insensitive): fewer say little and could point at a single employer.
	MinSalaryGroupSize      = 5
	MinSalaryGroupCompanies = 3
	// salaryBucket is the width of the salary histogram in CHF: the percentiles are
	// accurate to half of it.
	salaryBucket = 1000
	// salaryBandCurrency is the only currency the bands cover: amounts are never
	// converted, and mixing currencies would distort them.
	salaryBandCurrency = "CHF"
)

// SalaryBandFilter narrows GET /stats/salary-bands; zero values do not filter.
type SalaryBandFilter struct {
	Category      string   // a job category; byCategory then only holds it
	ExperienceMin int      // yearsOfExperience at least this
	Locations     []string // location contains any of them (case-insensitive, literal)
}

// SalaryBand holds the percentiles of the yearly salary midpoint of a group of jobs in
// CHF (rounded to 100); they are null below MinSalaryGroupSize jobs or
// MinSalaryGroupCompanies companies.
type SalaryBand struct {
	Count     int  `json:"count"`
	Companies int  `json:"companies"` // different companies among the jobs (named ones)
	P25       *int `json:"p25"`
	Median    *int `json:"median"`
	P75       *int `json:"p75"`
}

// CategorySalaryBand is the SalaryBand of one job category.
type CategorySalaryBand struct {
	Category string `json:"category"`
	SalaryBand
}

// SalaryBands is the result of GET /stats/salary-bands.
type SalaryBands struct {
	Currency     string `json:"currency"`     // always CHF
	Period       string `json:"period"`       // always year: gross per year
	MinGroupSize int    `json:"minGroupSize"` // groups with fewer jobs have no percentiles or are left out
	MinCompanies int    `json:"minCompanies"` // groups with fewer companies, likewise
	SalaryBand
	// ByCategory holds the categories with at least MinGroupSize jobs of at least
	// MinCompanies companies, most jobs first; a job counts in each of its categories.
	// HiddenCategories counts the others.
	ByCategory       []CategorySalaryBand `json:"byCategory"`
	HiddenCategories int                  `json:"hiddenCategories"`
}

// salaryBandPeriods are the periods of the salaries in the bands: hourly and daily
// rates (often contractors) would distort them; salary-coverage counts them.
var salaryBandPeriods = bson.A{"year", "month"}

// salaryBandsPipeline returns the histograms (salaryBucket wide, keyed by the rounded
// midpoint (salaryMin + salaryMax) / 2) of the yearly or monthly CHF salaries with both
// bounds matching f, overall and per category, and the number of different named
// companies of each. Open ranges ("ab CHF 100'000") have no midpoint and are left out.
func salaryBandsPipeline(f SalaryBandFilter) mongo.Pipeline {
	match := bson.D{
		{Key: "salaryCurrency", Value: salaryBandCurrency},
		{Key: "salaryPeriod", Value: bson.D{{Key: "$in", Value: salaryBandPeriods}}},
		{Key: "salaryMin", Value: bson.D{{Key: "$gt", Value: 0}}},
		{Key: "salaryMax", Value: bson.D{{Key: "$gt", Value: 0}}},
	}
	if f.Category != "" {
		match = append(match, bson.E{Key: "jobCategories", Value: f.Category})
	}
	if f.ExperienceMin > 0 {
		match = append(match, bson.E{Key: "yearsOfExperience", Value: bson.D{{Key: "$gte", Value: f.ExperienceMin}}})
	}
	if len(f.Locations) > 0 {
		or := bson.A{}
		for _, l := range f.Locations {
			or = append(or, bson.D{{Key: "location", Value: containsRegex(l)}})
		}
		match = append(match, bson.E{Key: "$or", Value: or})
	}
	categories := func() bson.A {
		stages := bson.A{bson.D{{Key: "$unwind", Value: "$jobCategories"}}}
		if f.Category != "" {
			stages = append(stages, bson.D{{Key: "$match", Value: bson.D{{Key: "jobCategories", Value: f.Category}}}})
		}
		return stages
	}
	named := bson.D{{Key: "$match", Value: bson.D{{Key: "company", Value: bson.D{{Key: "$ne", Value: ""}}}}}}
	byCategory := append(categories(), bson.D{{Key: "$group", Value: bson.D{
		{Key: "_id", Value: bson.D{{Key: "category", Value: "$jobCategories"}, {Key: "bucket", Value: "$bucket"}}},
		{Key: "n", Value: sumOne()},
	}}})
	byCategoryCompanies := append(categories(), named,
		bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: bson.D{
			{Key: "category", Value: "$jobCategories"}, {Key: "company", Value: "$company"},
		}}}}},
		bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$_id.category"}, {Key: "n", Value: sumOne()}}}},
	)
	return mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$project", Value: bson.D{
			{Key: "_id", Value: 0},
			{Key: "jobCategories", Value: 1},
			{Key: "company", Value: bson.D{{Key: "$toLower", Value: bson.D{{Key: "$trim", Value: bson.D{
				{Key: "input", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$company", ""}}}},
			}}}}}},
			{Key: "bucket", Value: bson.D{{Key: "$multiply", Value: bson.A{
				bson.D{{Key: "$round", Value: bson.A{bson.D{{Key: "$divide", Value: bson.A{
					bson.D{{Key: "$add", Value: bson.A{"$salaryMin", "$salaryMax"}}},
					2 * salaryBucket,
				}}}, 0}}},
				salaryBucket,
			}}}},
		}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "total", Value: bson.A{
				bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$bucket"}, {Key: "n", Value: sumOne()}}}},
			}},
			{Key: "companies", Value: bson.A{
				named,
				bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$company"}}}},
				bson.D{{Key: "$count", Value: "n"}},
			}},
			{Key: "byCategory", Value: byCategory},
			{Key: "byCategoryCompanies", Value: byCategoryCompanies},
		}}},
	}
}

// GetSalaryBands returns 25th percentile, median and 75th percentile of the yearly
// salary midpoint of the jobs matching f with a yearly or monthly CHF salary range
// (both bounds; see salaryBandsPipeline), over all of them and per category. Groups
// below MinSalaryGroupSize jobs or MinSalaryGroupCompanies companies get no
// percentiles (overall) or are left out (categories). The percentiles are interpolated
// between the closest ranks of a 1000-CHF histogram and rounded to 100 CHF.
func (s *JobStatsService) GetSalaryBands(ctx context.Context, f SalaryBandFilter) (SalaryBands, error) {
	res := SalaryBands{
		Currency:     salaryBandCurrency,
		Period:       "year",
		MinGroupSize: MinSalaryGroupSize,
		MinCompanies: MinSalaryGroupCompanies,
		ByCategory:   []CategorySalaryBand{},
	}
	rows, err := s.aggregate(ctx, heavyQueryTimeout, salaryBandsPipeline(f))
	if err != nil || len(rows) == 0 {
		return res, err
	}
	total := salaryHistogram{}
	for _, row := range facetRows(rows, "total") {
		total.add(row["_id"], toInt(row["n"]))
	}
	companies := 0
	if rows := facetRows(rows, "companies"); len(rows) > 0 {
		companies = toInt(rows[0]["n"])
	}
	res.SalaryBand = total.band(companies)
	categoryCompanies := map[string]int{}
	for _, row := range facetRows(rows, "byCategoryCompanies") {
		if c, _ := row["_id"].(string); c != "" {
			categoryCompanies[c] = toInt(row["n"])
		}
	}
	byCategory := map[string]salaryHistogram{}
	for _, row := range facetRows(rows, "byCategory") {
		id, _ := row["_id"].(bson.M)
		c, _ := id["category"].(string)
		if c == "" {
			continue
		}
		if byCategory[c] == nil {
			byCategory[c] = salaryHistogram{}
		}
		byCategory[c].add(id["bucket"], toInt(row["n"]))
	}
	for c, h := range byCategory {
		band := h.band(categoryCompanies[c])
		if band.P25 == nil {
			res.HiddenCategories++
			continue
		}
		res.ByCategory = append(res.ByCategory, CategorySalaryBand{Category: c, SalaryBand: band})
	}
	sort.Slice(res.ByCategory, func(i, j int) bool {
		a, b := res.ByCategory[i], res.ByCategory[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Category < b.Category
	})
	return res, nil
}

// salaryHistogram counts yearly salaries by bucket (key: CHF).
type salaryHistogram map[int64]int

func (h salaryHistogram) add(bucket interface{}, n int) {
	v, ok := toFloat(bucket)
	if !ok || v <= 0 || n <= 0 {
		return
	}
	h[int64(math.Round(v))] += n
}

// band returns count and companies and, from MinSalaryGroupSize jobs and
// MinSalaryGroupCompanies companies on, p25, median and p75 of h.
func (h salaryHistogram) band(companies int) SalaryBand {
	keys := make([]int64, 0, len(h))
	n := 0
	for k, c := range h {
		keys = append(keys, k)
		n += c
	}
	b := SalaryBand{Count: n, Companies: companies}
	if n < MinSalaryGroupSize || companies < MinSalaryGroupCompanies {
		return b
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	// at returns the value of rank r (0-based) among the sorted salaries.
	at := func(r int) float64 {
		for _, k := range keys {
			if r < h[k] {
				return float64(k)
			}
			r -= h[k]
		}
		return float64(keys[len(keys)-1])
	}
	pct := func(p float64) *int {
		pos := p * float64(n-1)
		lo, hi := int(math.Floor(pos)), int(math.Ceil(pos))
		v := int(math.Round((at(lo)+(at(hi)-at(lo))*(pos-float64(lo)))/100) * 100)
		return &v
	}
	b.P25, b.Median, b.P75 = pct(0.25), pct(0.5), pct(0.75)
	return b
}

// SalaryCoverageGroup is how many jobs of a group state a salary.
type SalaryCoverageGroup struct {
	Total int `json:"total"`
	// WithSalary counts the jobs with a structured salary (any currency); Percentage is
	// its share of Total (one decimal).
	WithSalary int     `json:"withSalary"`
	Percentage float64 `json:"percentage"`
	// WithSalaryText counts the jobs with a salary text, readable or not.
	WithSalaryText int `json:"withSalaryText"`
	// WithHourlyOrDailyRate counts the jobs of WithSalary stated per hour or day: they
	// are left out of the salary bands.
	WithHourlyOrDailyRate int `json:"withHourlyOrDailyRate"`
}

// CategorySalaryCoverage is the SalaryCoverageGroup of one job category.
type CategorySalaryCoverage struct {
	Category string `json:"category"`
	SalaryCoverageGroup
}

// MonthSalaryCoverage is the SalaryCoverageGroup of the jobs posted in one month.
type MonthSalaryCoverage struct {
	Month string `json:"month"` // YYYY-MM of postingDate
	SalaryCoverageGroup
}

// SalaryCoverage is the result of GET /stats/salary-coverage.
type SalaryCoverage struct {
	SalaryCoverageGroup
	ByCategory []CategorySalaryCoverage `json:"byCategory"`
	ByMonth    []MonthSalaryCoverage    `json:"byMonth"`
}

// salaryCoveragePipeline counts all jobs, those with a structured salary and those with
// a salary text, overall, per category and per month of postingDate (jobs without a
// posting date are left out of the months).
func salaryCoveragePipeline() mongo.Pipeline {
	flag := func(cond bson.D) bson.D {
		return bson.D{{Key: "$cond", Value: bson.A{cond, 1, 0}}}
	}
	counts := bson.D{
		{Key: "total", Value: sumOne()},
		{Key: "withSalary", Value: bson.D{{Key: "$sum", Value: "$structured"}}},
		{Key: "withText", Value: bson.D{{Key: "$sum", Value: "$text"}}},
		{Key: "withRate", Value: bson.D{{Key: "$sum", Value: "$rate"}}},
	}
	group := func(id interface{}) bson.D {
		return bson.D{{Key: "$group", Value: append(bson.D{{Key: "_id", Value: id}}, counts...)}}
	}
	return mongo.Pipeline{
		{{Key: "$project", Value: bson.D{
			{Key: "_id", Value: 0},
			{Key: "jobCategories", Value: 1},
			{Key: "month", Value: bson.D{{Key: "$cond", Value: bson.A{
				bson.D{{Key: "$gt", Value: bson.A{"$postingDate", minPostingDate}}},
				postingDateString(monthFormat),
				nil,
			}}}},
			{Key: "structured", Value: flag(bson.D{{Key: "$or", Value: bson.A{
				bson.D{{Key: "$gt", Value: bson.A{"$salaryMin", 0}}},
				bson.D{{Key: "$gt", Value: bson.A{"$salaryMax", 0}}},
			}}})},
			{Key: "rate", Value: flag(bson.D{{Key: "$and", Value: bson.A{
				bson.D{{Key: "$or", Value: bson.A{
					bson.D{{Key: "$gt", Value: bson.A{"$salaryMin", 0}}},
					bson.D{{Key: "$gt", Value: bson.A{"$salaryMax", 0}}},
				}}},
				bson.D{{Key: "$in", Value: bson.A{"$salaryPeriod", bson.A{"hour", "day"}}}},
			}}})},
			{Key: "text", Value: flag(bson.D{{Key: "$and", Value: bson.A{
				bson.D{{Key: "$eq", Value: bson.A{bson.D{{Key: "$type", Value: "$salary"}}, "string"}}},
				bson.D{{Key: "$ne", Value: bson.A{"$salary", ""}}},
			}}})},
		}}},
		{{Key: "$facet", Value: bson.D{
			{Key: "total", Value: bson.A{group(nil)}},
			{Key: "byCategory", Value: bson.A{
				bson.D{{Key: "$unwind", Value: "$jobCategories"}},
				group("$jobCategories"),
			}},
			{Key: "byMonth", Value: bson.A{
				bson.D{{Key: "$match", Value: bson.D{{Key: "month", Value: bson.D{{Key: "$ne", Value: nil}}}}}},
				group("$month"),
			}},
		}}},
	}
}

func coverageGroup(row bson.M) SalaryCoverageGroup {
	g := SalaryCoverageGroup{
		Total:                 toInt(row["total"]),
		WithSalary:            toInt(row["withSalary"]),
		WithSalaryText:        toInt(row["withText"]),
		WithHourlyOrDailyRate: toInt(row["withRate"]),
	}
	g.Percentage = sharePct(g.WithSalary, g.Total)
	return g
}

// GetSalaryCoverage returns how many jobs state a salary (structured, and as text):
// overall, per category (most jobs first; a job counts in each of its categories) and
// per month of postingDate (oldest first).
func (s *JobStatsService) GetSalaryCoverage(ctx context.Context) (SalaryCoverage, error) {
	res := SalaryCoverage{ByCategory: []CategorySalaryCoverage{}, ByMonth: []MonthSalaryCoverage{}}
	rows, err := s.aggregate(ctx, heavyQueryTimeout, salaryCoveragePipeline())
	if err != nil || len(rows) == 0 {
		return res, err
	}
	if total := facetRows(rows, "total"); len(total) > 0 {
		res.SalaryCoverageGroup = coverageGroup(total[0])
	}
	for _, row := range facetRows(rows, "byCategory") {
		if c, _ := row["_id"].(string); c != "" {
			res.ByCategory = append(res.ByCategory, CategorySalaryCoverage{Category: c, SalaryCoverageGroup: coverageGroup(row)})
		}
	}
	sort.Slice(res.ByCategory, func(i, j int) bool {
		a, b := res.ByCategory[i], res.ByCategory[j]
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return a.Category < b.Category
	})
	for _, row := range facetRows(rows, "byMonth") {
		if m, _ := row["_id"].(string); m != "" {
			res.ByMonth = append(res.ByMonth, MonthSalaryCoverage{Month: m, SalaryCoverageGroup: coverageGroup(row)})
		}
	}
	sort.Slice(res.ByMonth, func(i, j int) bool { return res.ByMonth[i].Month < res.ByMonth[j].Month })
	return res, nil
}

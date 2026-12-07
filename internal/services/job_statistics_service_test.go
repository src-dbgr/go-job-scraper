package services

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// matchesKnownPositive reports whether a $match stage before the first stage that
// reads the field as a value ($group, $project, $bucket via $facet) keeps only field > 0.
func matchesKnownPositive(p mongo.Pipeline, field string) bool {
	for _, stage := range p {
		switch stage[0].Key {
		case "$match":
			for _, cond := range stage[0].Value.(bson.D) {
				if cond.Key != field {
					continue
				}
				ops, ok := cond.Value.(bson.D)
				if !ok {
					continue
				}
				for _, op := range ops {
					if op.Key == "$gt" && op.Value == 0 {
						return true
					}
				}
			}
		case "$group", "$project", "$facet", "$bucket":
			return false
		}
	}
	return false
}

func TestUnknownValuesAreFilteredBeforeAggregation(t *testing.T) {
	cases := []struct {
		name  string
		run   func(s *JobStatisticsService) error
		field string
	}{
		{"avg-experience-by-category", func(s *JobStatisticsService) error {
			_, err := s.GetAvgExperienceByCategory(context.Background())
			return err
		}, "yearsOfExperience"},
		{"skills-by-experience-level", func(s *JobStatisticsService) error {
			_, err := s.GetSkillsByExperienceLevel(context.Background())
			return err
		}, "yearsOfExperience"},
		{"benefits-by-company-size", func(s *JobStatisticsService) error {
			_, err := s.GetBenefitsByCompanySize(context.Background())
			return err
		}, "companySize"},
		{"job-categories-by-company-size", func(s *JobStatisticsService) error {
			_, err := s.GetJobCategoriesByCompanySize(context.Background())
			return err
		}, "companySize"},
		{"avg-salary-by-education", func(s *JobStatisticsService) error {
			_, err := s.GetAvgSalaryByEducation(context.Background())
			return err
		}, "salaryValue"},
		{"cohort experience", func(s *JobStatisticsService) error {
			_, err := s.GetDevCohortExperience(context.Background(), "architect")
			return err
		}, "yearsOfExperience"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &aggStorage{}
			if err := tc.run(NewJobStatisticsService(st)); err != nil {
				t.Fatal(err)
			}
			if !matchesKnownPositive(st.pipeline, tc.field) {
				t.Fatalf("pipeline does not drop unknown %s (0/missing) before aggregating: %v", tc.field, st.pipeline)
			}
		})
	}
}

func TestCohortSummaryAverageExcludesUnknownExperience(t *testing.T) {
	st := &aggStorage{result: []bson.M{{
		"total": bson.A{bson.M{"n": int32(3)}},
		"exp":   bson.A{},
	}}}
	got, err := NewJobStatisticsService(st).GetDevCohortSummary(context.Background(), "senior")
	if err != nil {
		t.Fatal(err)
	}
	facet := st.pipeline[1][0].Value.(bson.D)
	var expStages bson.A
	for _, e := range facet {
		if e.Key == "exp" {
			expStages = e.Value.(bson.A)
		}
	}
	if len(expStages) == 0 || !matchesKnownPositive(mongo.Pipeline{expStages[0].(bson.D)}, "yearsOfExperience") {
		t.Fatalf("exp facet does not drop unknown experience: %v", expStages)
	}
	for _, row := range got {
		if row["metric"] == "avgExperienceYears" && row["value"] != nil {
			t.Fatalf("avgExperienceYears = %v without known values, want null", row["value"])
		}
	}
}

func TestCompanySizeDistributionTreatsZeroAsUnknown(t *testing.T) {
	st := &aggStorage{}
	if _, err := NewJobStatisticsService(st).GetCompanySizeDistribution(context.Background()); err != nil {
		t.Fatal(err)
	}
	sizes := st.pipeline[0][0].Value.(bson.D)[0].Value.(bson.A)
	bucket := sizes[0].(bson.D)[0].Value.(bson.D)
	var boundaries bson.A
	var def interface{}
	for _, e := range bucket {
		switch e.Key {
		case "boundaries":
			boundaries = e.Value.(bson.A)
		case "default":
			def = e.Value
		}
	}
	// 0 must lie below the first boundary so that it lands in the default bucket.
	if len(boundaries) == 0 || boundaries[0] != 1 || def != "Unknown" {
		t.Fatalf("boundaries = %v, default = %v; want first boundary 1 and default Unknown", boundaries, def)
	}
}

func TestCompaniesBySmallExcludesUnknownSize(t *testing.T) {
	st := &aggStorage{}
	if _, err := NewJobStatisticsService(st).GetCompaniesBySizeAndType(context.Background(), "small"); err != nil {
		t.Fatal(err)
	}
	if !matchesKnownPositive(st.pipeline, "companySize") {
		t.Fatalf("small companies include companySize 0: %v", st.pipeline[0])
	}
}

func TestCompaniesBySizeIgnoresUnknownSize(t *testing.T) {
	st := &aggStorage{}
	if _, err := NewJobStatisticsService(st).GetCompaniesBySize(context.Background()); err != nil {
		t.Fatal(err)
	}
	group := st.pipeline[0][0].Value.(bson.D)
	for _, e := range group {
		if e.Key != "companySize" {
			continue
		}
		acc := e.Value.(bson.D)[0]
		if acc.Key != "$max" {
			t.Fatalf("companySize accumulator = %s, want $max (a known size beats 0)", acc.Key)
		}
		cond, ok := acc.Value.(bson.D)
		if !ok || cond[0].Key != "$cond" || cond[0].Value.(bson.A)[2] != nil {
			t.Fatalf("companySize does not map 0 to null: %v", acc.Value)
		}
		return
	}
	t.Fatal("no companySize in $group")
}

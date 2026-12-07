package services

import (
	"context"
	"regexp"
	"testing"

	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// aggStorage answers AggregateJobs with a fixed result and records the pipeline.
// Other methods are not used; calling one panics on the nil interface.
type aggStorage struct {
	storage.Storage
	result   []bson.M
	pipeline mongo.Pipeline
}

func (a *aggStorage) AggregateJobs(_ context.Context, p mongo.Pipeline) ([]bson.M, error) {
	a.pipeline = p
	return a.result, nil
}

func TestLocationCountPipelineEscapesTerms(t *testing.T) {
	p := locationCountPipeline([]string{"Zürich", "a.*b"})
	or := p[0][0].Value.(bson.D)[0].Value.(bson.A)
	if len(or) != 2 {
		t.Fatalf("$or has %d clauses, want 2", len(or))
	}
	re := or[1].(bson.D)[0].Value.(primitive.Regex)
	if re.Options != "i" || regexp.MustCompile(re.Pattern).MatchString("aXXb") {
		t.Fatalf("term not matched literally: %+v", re)
	}
	if p[1][0].Key != "$count" {
		t.Fatalf("last stage = %v, want $count", p[1][0].Key)
	}
}

func TestCountJobsByLocation(t *testing.T) {
	for name, tt := range map[string]struct {
		result []bson.M
		want   int64
	}{
		"int32":    {[]bson.M{{"count": int32(42)}}, 42},
		"int64":    {[]bson.M{{"count": int64(7)}}, 7},
		"no match": {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			st := &aggStorage{result: tt.result}
			got, err := NewJobStatisticsService(st).CountJobsByLocation(context.Background(), []string{"bern"})
			if err != nil || got != tt.want {
				t.Fatalf("got %d, %v; want %d", got, err, tt.want)
			}
		})
	}
}

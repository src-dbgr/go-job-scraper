package services

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// locationCountPipeline counts jobs whose location contains any of terms
// (case-insensitive, matched literally).
func locationCountPipeline(terms []string) mongo.Pipeline {
	or := bson.A{}
	for _, term := range terms {
		or = append(or, bson.D{{Key: "location", Value: containsRegex(term)}})
	}
	return mongo.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "$or", Value: or}}}},
		{{Key: "$count", Value: "count"}},
	}
}

// CountJobsByLocation returns the number of jobs whose location contains any of terms.
// It replaces loading every job into Grafana just to count per city.
func (s *JobStatisticsService) CountJobsByLocation(ctx context.Context, terms []string) (int64, error) {
	if len(terms) == 0 {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	results, err := s.storage.AggregateJobs(ctx, locationCountPipeline(terms))
	if err != nil {
		return 0, err
	}
	if len(results) == 0 { // $count emits no document when nothing matches
		return 0, nil
	}
	switch n := results[0]["count"].(type) {
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	default:
		return 0, fmt.Errorf("unexpected $count result %T", n)
	}
}

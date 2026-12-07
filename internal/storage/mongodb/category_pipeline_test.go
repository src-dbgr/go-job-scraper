package mongodb

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

// jobCategories is an array; the pipeline must unwind it before grouping so that
// each _id is a single category string.
func TestJobCountByCategoryPipeline_UnwindsBeforeGroup(t *testing.T) {
	pipeline := jobCountByCategoryPipeline()
	if len(pipeline) != 2 {
		t.Fatalf("pipeline has %d stages, want 2", len(pipeline))
	}

	unwind := pipeline[0].Map()
	if got := unwind["$unwind"]; got != "$jobCategories" {
		t.Errorf("stage 0 $unwind = %v, want $jobCategories", got)
	}

	group, ok := pipeline[1].Map()["$group"].(bson.D)
	if !ok {
		t.Fatalf("stage 1 is not a $group stage: %v", pipeline[1])
	}
	if got := group.Map()["_id"]; got != "$jobCategories" {
		t.Errorf("$group _id = %v, want $jobCategories", got)
	}
}

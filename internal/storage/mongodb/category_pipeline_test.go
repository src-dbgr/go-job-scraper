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

	if got := lookup(pipeline[0], "$unwind"); got != "$jobCategories" {
		t.Errorf("stage 0 $unwind = %v, want $jobCategories", got)
	}

	group, ok := lookup(pipeline[1], "$group").(bson.D)
	if !ok {
		t.Fatalf("stage 1 is not a $group stage: %v", pipeline[1])
	}
	if got := lookup(group, "_id"); got != "$jobCategories" {
		t.Errorf("$group _id = %v, want $jobCategories", got)
	}
}

// lookup returns the value of key in d, or nil.
func lookup(d bson.D, key string) interface{} {
	for _, e := range d {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

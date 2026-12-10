package services

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

func TestSkillDisplayName(t *testing.T) {
	tests := []struct {
		key       string
		spellings map[string]int
		want      string
	}{
		{"java", map[string]int{"java": 9, "JAVA": 1}, "Java"},         // canonical name wins
		{"c++", map[string]int{"c++": 3}, "C++"},                       // canonical with symbols
		{"golang", map[string]int{"golang": 3, "Golang": 2}, "golang"}, // an alias keeps its own spelling
		{"project management", map[string]int{"Project management": 103, "Project Management": 63}, "Project management"},
		{"data analysis", map[string]int{"data analysis": 2, "Data Analysis": 2}, "Data Analysis"}, // tie: byte order
		{"abacus erp", nil, "abacus erp"},                                                          // no spellings: the key
	}
	for _, tt := range tests {
		if got := skillDisplayName(tt.key, tt.spellings); got != tt.want {
			t.Errorf("skillDisplayName(%q) = %q, want %q", tt.key, got, tt.want)
		}
	}
}

func TestDisplaySkillNames_KeepsRowsWithoutSkill(t *testing.T) {
	rows := []bson.M{
		{"_id": nil, "count": int32(2), "spellings": bson.A{}},
		{"_id": bson.M{"location": "Bern"}, "count": int32(1)},
	}
	got := displaySkillNames(rows, false)
	if got[0]["_id"] != nil || got[0]["spellings"] != nil {
		t.Fatalf("row without skill changed: %v", got[0])
	}
	got = displaySkillNames(rows[1:], true)
	if id := got[0]["_id"].(bson.M); len(id) != 1 || id["location"] != "Bern" {
		t.Fatalf("row without skill changed: %v", got[0])
	}
}

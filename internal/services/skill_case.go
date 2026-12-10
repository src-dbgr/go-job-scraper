package services

import (
	"strings"

	"job-scraper/internal/parser"

	"go.mongodb.org/mongo-driver/bson"
)

// Skill statistics over all jobs group skills case-insensitively: jobs stored before the
// skill normalisation hold "Project management" next to "Project Management" or "java"
// next to "Java". The skill is grouped by its exact spelling first, then by its lowercase
// form, remembering how often each spelling occurred; displaySkillNames then picks one
// name per skill.

// skillSpellingsField holds, per lowercase skill, the spellings and their counts until
// displaySkillNames removes it.
const skillSpellingsField = "spellings"

// skillGroupStages count documents per dims (other _id fields, expressions of the
// incoming documents) and skill, case-insensitively. With no dims _id is the lowercase
// skill, otherwise _id holds the dims and skill (lowercase). count is the sum over all
// spellings. Run displaySkillNames on the result.
func skillGroupStages(dims bson.D, skill string) []bson.D {
	exactID, foldedID := interface{}(skill), interface{}(bson.D{{Key: "$toLower", Value: "$_id"}})
	spelling := "$_id"
	if len(dims) > 0 {
		exact := append(bson.D{}, dims...)
		exact = append(exact, bson.E{Key: "skill", Value: skill})
		folded := bson.D{}
		for _, d := range dims {
			folded = append(folded, bson.E{Key: d.Key, Value: "$_id." + d.Key})
		}
		folded = append(folded, bson.E{Key: "skill", Value: bson.D{{Key: "$toLower", Value: "$_id.skill"}}})
		exactID, foldedID, spelling = exact, folded, "$_id.skill"
	}
	return []bson.D{
		groupCount(exactID),
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: foldedID},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: "$count"}}},
			{Key: skillSpellingsField, Value: bson.D{{Key: "$push", Value: bson.D{
				{Key: "name", Value: spelling},
				{Key: "count", Value: "$count"},
			}}}},
		}}},
	}
}

// displaySkillNames replaces the lowercase skill of every row (the _id itself if nested
// is false, else _id.skill) with its display name and drops the spellings. The display
// name is the canonical name from the skill taxonomy if the skill is one ("java" ->
// "Java"), otherwise the spelling that occurs most often over all rows (ties: the first
// in byte order), so a skill has the same name in every row.
func displaySkillNames(rows []bson.M, nested bool) []bson.M {
	counts := map[string]map[string]int{}
	for _, row := range rows {
		key, ok := skillKey(row, nested)
		if !ok {
			continue
		}
		spellings, _ := row[skillSpellingsField].(bson.A)
		for _, item := range spellings {
			sp, ok := item.(bson.M)
			if !ok {
				continue
			}
			name, ok := sp["name"].(string)
			if !ok {
				continue
			}
			if counts[key] == nil {
				counts[key] = map[string]int{}
			}
			counts[key][name] += toInt(sp["count"])
		}
	}

	names := make(map[string]string, len(counts))
	for key, spellings := range counts {
		names[key] = skillDisplayName(key, spellings)
	}
	for _, row := range rows {
		delete(row, skillSpellingsField)
		key, ok := skillKey(row, nested)
		if !ok {
			continue
		}
		name, ok := names[key]
		if !ok {
			continue
		}
		if nested {
			row["_id"].(bson.M)["skill"] = name
		} else {
			row["_id"] = name
		}
	}
	return rows
}

// skillKey returns the lowercase skill of row.
func skillKey(row bson.M, nested bool) (string, bool) {
	if !nested {
		key, ok := row["_id"].(string)
		return key, ok
	}
	id, ok := row["_id"].(bson.M)
	if !ok {
		return "", false
	}
	key, ok := id["skill"].(string)
	return key, ok
}

// skillDisplayName picks the name of the lowercase skill key from its spellings and
// their counts; see displaySkillNames.
func skillDisplayName(key string, spellings map[string]int) string {
	if canon, aliases := parser.CanonicalSkill(key); len(aliases) > 0 && strings.EqualFold(canon, key) {
		return canon
	}
	best, bestCount := key, -1
	for name, n := range spellings {
		if n > bestCount || (n == bestCount && name < best) {
			best, bestCount = name, n
		}
	}
	return best
}

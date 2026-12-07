package services

import (
	"math"
	"time"

	"job-scraper/internal/models"

	"go.mongodb.org/mongo-driver/bson"
)

// Building blocks shared by the statistics pipelines.

// Formats for postingDateString.
const (
	monthFormat = "%Y-%m"
	dayFormat   = "%Y-%m-%d"
)

// contractPattern matches employment types that count as contract work. "temporary" is
// what the LLM normalisation (parser.NormalizeEmploymentType) makes of "befristet", so
// limited-term jobs keep counting as before. "befristet" needs a word start, otherwise
// "unbefristet" (permanent) would count as contract work.
const contractPattern = `contract|freelance|contractor|\bbefristet|temporary`

// sumOne is the accumulator {$sum: 1}.
func sumOne() bson.D {
	return bson.D{{Key: "$sum", Value: 1}}
}

// groupCount is a $group stage counting documents per id.
func groupCount(id interface{}) bson.D {
	return bson.D{{Key: "$group", Value: bson.D{
		{Key: "_id", Value: id},
		{Key: "count", Value: sumOne()},
	}}}
}

// sortDesc is a $sort stage on field, largest first.
func sortDesc(field string) bson.D {
	return bson.D{{Key: "$sort", Value: bson.D{{Key: field, Value: -1}}}}
}

// renameIDWithCount is a $project stage {name: "$_id", count: 1, _id: 0}.
func renameIDWithCount(name string) bson.D {
	return bson.D{{Key: "$project", Value: bson.D{
		{Key: name, Value: "$_id"},
		{Key: "count", Value: 1},
		{Key: "_id", Value: 0},
	}}}
}

// postingDateString formats postingDate with format (monthFormat or dayFormat).
func postingDateString(format string) bson.D {
	return bson.D{{Key: "$dateToString", Value: bson.D{
		{Key: "format", Value: format},
		{Key: "date", Value: "$postingDate"},
	}}}
}

// notNull matches documents whose field is neither null nor missing.
func notNull(field string) bson.D {
	return bson.D{{Key: field, Value: bson.D{{Key: "$ne", Value: nil}}}}
}

// workTypeExpr maps the boolean at field to "Remote" (true) or "On-site" (anything else).
func workTypeExpr(field string) bson.D {
	return bson.D{{Key: "$cond", Value: bson.D{
		{Key: "if", Value: bson.D{{Key: "$eq", Value: bson.A{field, true}}}},
		{Key: "then", Value: "Remote"},
		{Key: "else", Value: "On-site"},
	}}}
}

// knownPositive matches documents whose numeric field holds a known value. The LLM
// writes 0 when a posting does not state companySize or yearsOfExperience, so 0,
// negative values, null and a missing field all count as unknown and stay out of
// buckets, averages and min/max.
func knownPositive(field string) bson.D {
	return bson.D{{Key: field, Value: bson.D{{Key: "$gt", Value: 0}}}}
}

// companySizeBucket maps a known companySize to Small (1-50), Medium (51-250) or
// Large (> 250). Use it only after a knownPositive("companySize") match.
func companySizeBucket() bson.D {
	return bson.D{{Key: "$switch", Value: bson.D{
		{Key: "branches", Value: bson.A{
			bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$companySize", 50}}}}, {Key: "then", Value: "Small"}},
			bson.D{{Key: "case", Value: bson.D{{Key: "$lte", Value: bson.A{"$companySize", 250}}}}, {Key: "then", Value: "Medium"}},
		}},
		{Key: "default", Value: "Large"},
	}}}
}

// devCategoryMatch matches jobs with at least one Dev category (the IT role family the
// /stats/dev endpoints cover). After an $unwind of jobCategories it keeps the Dev ones.
func devCategoryMatch() bson.D {
	return bson.D{{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}}}
}

// datedDevMatch matches Dev jobs that have a posting date.
func datedDevMatch() bson.D {
	return bson.D{
		{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
		{Key: "postingDate", Value: bson.D{{Key: "$ne", Value: nil}}},
	}
}

// postingWindowMatch matches Dev jobs posted in [from, to).
func postingWindowMatch(from, to time.Time) bson.D {
	return bson.D{
		{Key: "jobCategories", Value: bson.D{{Key: "$in", Value: models.DevFocusCategories}}},
		{Key: "postingDate", Value: bson.D{
			{Key: "$gte", Value: from},
			{Key: "$lt", Value: to},
		}},
	}
}

// whitelistedSkillStages unwinds the skill array src, lower-cases each skill into dst and
// keeps only skills on the tech whitelist.
func whitelistedSkillStages(src, dst string) []bson.D {
	return []bson.D{
		{{Key: "$unwind", Value: "$" + src}},
		{{Key: "$addFields", Value: bson.D{
			{Key: dst, Value: bson.D{{Key: "$toLower", Value: "$" + src}}},
		}}},
		{{Key: "$match", Value: bson.D{
			{Key: dst, Value: bson.D{{Key: "$in", Value: models.TechSkillWhitelistNorm}}},
		}}},
	}
}

// metroExpr maps free-text Swiss locations into a small metro set for dashboards.
func metroExpr() bson.D {
	metroCase := func(pattern, metro string) bson.D {
		return bson.D{
			{Key: "case", Value: bson.D{{Key: "$regexMatch", Value: bson.D{
				{Key: "input", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$location", ""}}}},
				{Key: "regex", Value: pattern},
				{Key: "options", Value: "i"},
			}}}},
			{Key: "then", Value: metro},
		}
	}
	return bson.D{{Key: "$switch", Value: bson.D{
		{Key: "branches", Value: bson.A{
			metroCase(`z[uü]rich`, "Zürich"),
			metroCase(`\bbasel\b`, "Basel"),
			metroCase(`\bbern\b`, "Bern"),
			metroCase(`gen(ève|eve|f)\b`, "Genève"),
			metroCase(`\bzug\b`, "Zug"),
			metroCase(`lausanne`, "Lausanne"),
			metroCase(`winterthur`, "Winterthur"),
		}},
		{Key: "default", Value: "Other"},
	}}}
}

// sharePct returns part as a percentage of total, rounded to one decimal; 0 if total is 0.
func sharePct(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return round1(float64(part) / float64(total) * 100)
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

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

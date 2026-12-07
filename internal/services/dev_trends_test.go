package services

import (
	"context"
	"net/url"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"
)

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func TestParseSkillMoverWindows(t *testing.T) {
	// 23:30 CET is 22:30 UTC, still the 7th: the windows are computed in UTC.
	now := time.Date(2026, 12, 7, 23, 30, 0, 0, time.FixedZone("CET", 3600))

	cases := []struct {
		name  string
		query string
		want  SkillMoverWindows
	}{
		{"default months", "", SkillMoverWindows{
			EarlyFrom: day(2025, 12, 8), EarlyTo: day(2026, 6, 8),
			LateFrom: day(2026, 6, 8), LateTo: day(2026, 12, 8),
		}},
		{"months=1", "months=1", SkillMoverWindows{
			EarlyFrom: day(2026, 10, 8), EarlyTo: day(2026, 11, 8),
			LateFrom: day(2026, 11, 8), LateTo: day(2026, 12, 8),
		}},
		{"explicit dates", "fromA=2024-05-01&toA=2024-12-01&fromB=2026-06-01&toB=2026-12-08", SkillMoverWindows{
			EarlyFrom: day(2024, 5, 1), EarlyTo: day(2024, 12, 1),
			LateFrom: day(2026, 6, 1), LateTo: day(2026, 12, 8),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q, _ := url.ParseQuery(tc.query)
			got, err := ParseSkillMoverWindows(q, now)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("windows = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseSkillMoverWindowsInvalid(t *testing.T) {
	now := day(2026, 12, 7)
	for _, query := range []string{
		"months=0",
		"months=37",
		"months=x",
		"months=",
		"fromA=2024-05-01", // partial
		"fromA=2024-05-01&toA=2024-12-01&fromB=2026-06-01",                // partial
		"fromA=2024-13-01&toA=2024-12-01&fromB=2026-06-01&toB=2026-12-01", // bad date
		"fromA=2024-12-01&toA=2024-05-01&fromB=2026-06-01&toB=2026-12-01", // reversed
		"fromA=2024-05-01&toA=2024-12-01&fromB=2026-06-01&toB=2026-12-01&months=3",
	} {
		t.Run(query, func(t *testing.T) {
			q, _ := url.ParseQuery(query)
			if _, err := ParseSkillMoverWindows(q, now); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func windowResult(total int, skills map[string]int) []bson.M {
	arr := bson.A{}
	for sk, n := range skills {
		arr = append(arr, bson.M{"_id": sk, "count": int32(n)})
	}
	totalArr := bson.A{}
	if total > 0 {
		totalArr = append(totalArr, bson.M{"n": int32(total)})
	}
	return []bson.M{{"total": totalArr, "skills": arr}}
}

func TestSkillMoversEmptyEarlyWindowIsNotRising(t *testing.T) {
	w := SkillMoverWindows{
		EarlyFrom: day(2025, 12, 8), EarlyTo: day(2026, 6, 8),
		LateFrom: day(2026, 6, 8), LateTo: day(2026, 12, 8),
	}
	rows := skillMoverRows(w, nil, nil, 0, map[string]float64{"go": 50}, map[string]int{"go": 2}, 4)
	if len(rows) != 1 {
		t.Fatalf("rows = %v, want one for go", rows)
	}
	r := rows[0]
	if r["direction"] != "unknown" || r["deltaPp"] != nil || r["shareEarly"] != nil {
		t.Fatalf("row = %v, want direction unknown and no delta/early share", r)
	}
	if r["shareLate"] != 50.0 || r["lowConfidence"] != true {
		t.Fatalf("row = %v, want shareLate 50 and lowConfidence", r)
	}
	if r["windowEarly"] != "2025-12-08..2026-06-07" || r["windowLate"] != "2026-06-08..2026-12-07" {
		t.Fatalf("window labels = %v / %v", r["windowEarly"], r["windowLate"])
	}
}

func TestSkillMoversLowConfidenceChecksBothWindows(t *testing.T) {
	w := SkillMoverWindows{EarlyFrom: day(2026, 1, 1), EarlyTo: day(2026, 2, 1), LateFrom: day(2026, 2, 1), LateTo: day(2026, 3, 1)}
	shares := func(v float64) map[string]float64 { return map[string]float64{"go": v} }
	counts := map[string]int{"go": 10}

	thinEarly := skillMoverRows(w, shares(10), counts, 10, shares(20), counts, 500)
	if thinEarly[0]["lowConfidence"] != true || thinEarly[0]["direction"] != "rising" {
		t.Fatalf("thin early window: %v, want lowConfidence and rising", thinEarly[0])
	}
	enough := skillMoverRows(w, shares(10), counts, 500, shares(9.8), counts, 500)
	if enough[0]["lowConfidence"] != false || enough[0]["direction"] != "flat" || enough[0]["note"] != "" {
		t.Fatalf("both windows large: %v, want flat without lowConfidence", enough[0])
	}
}

func TestSkillMoversSortsUnknownLast(t *testing.T) {
	w := SkillMoverWindows{EarlyFrom: day(2026, 1, 1), EarlyTo: day(2026, 2, 1), LateFrom: day(2026, 2, 1), LateTo: day(2026, 3, 1)}
	rows := skillMoverRows(w,
		map[string]float64{"go": 10, "java": 30}, map[string]int{"go": 1, "java": 3}, 10,
		map[string]float64{"go": 40, "java": 10, "rust": 10}, map[string]int{"go": 4, "java": 1, "rust": 1}, 10)
	var order []string
	for _, r := range rows {
		order = append(order, r["skill"].(string))
	}
	// rust has a delta too (0 early): +10; go +30; java -20.
	want := []string{"go", "rust", "java"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

func TestGetDevSkillMoversQueriesBothWindows(t *testing.T) {
	st := &aggStorage{result: windowResult(0, nil)}
	w := SkillMoverWindows{EarlyFrom: day(2026, 1, 1), EarlyTo: day(2026, 2, 1), LateFrom: day(2026, 2, 1), LateTo: day(2026, 3, 1)}
	rows, err := NewJobStatisticsService(st).GetDevSkillMovers(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	if rows == nil || len(rows) != 0 {
		t.Fatalf("rows = %v, want empty non-nil", rows)
	}
	date := st.pipeline[0][0].Value.(bson.D)[1].Value.(bson.D)
	if date[0].Value != w.LateFrom || date[1].Value != w.LateTo {
		t.Fatalf("last aggregation window = %v, want the late window", date)
	}
}

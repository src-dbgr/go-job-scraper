package parser

import (
	"testing"

	"job-scraper/internal/models"

	"github.com/stretchr/testify/assert"
)

func TestParseSalary(t *testing.T) {
	cases := []struct {
		in       string
		benefits []string
		want     SalaryRange
		ok       bool
	}{
		// Yearly ranges in the usual Swiss notations.
		{in: "120000-160000 CHF", want: SalaryRange{120000, 160000, "CHF", "year"}, ok: true},
		{in: "CHF 120'000 - 140'000", want: SalaryRange{120000, 140000, "CHF", "year"}, ok: true},
		{in: "CHF 110’000 – 130’000", want: SalaryRange{110000, 130000, "CHF", "year"}, ok: true},
		{in: "90'000-110'000", want: SalaryRange{90000, 110000, "CHF", "year"}, ok: true},
		{in: "105,000 - 130,000 CHF per year", want: SalaryRange{105000, 130000, "CHF", "year"}, ok: true},
		{in: "CHF 85,000 - CHF 95,000 per year", want: SalaryRange{85000, 95000, "CHF", "year"}, ok: true},
		{in: "130,000 to 150,000 CHF yearly", want: SalaryRange{130000, 150000, "CHF", "year"}, ok: true},
		{in: "150,000 - 170,000 CHF (annual gross salary)", want: SalaryRange{150000, 170000, "CHF", "year"}, ok: true},
		{in: "Jahreslohn CHF 110'000 bis 130'000 inkl. 13. Monatslohn", want: SalaryRange{110000, 130000, "CHF", "year"}, ok: true},
		{in: "Fr. 95'000.– bis Fr. 115'000.–", want: SalaryRange{95000, 115000, "CHF", "year"}, ok: true},
		{in: "CHF 120'000 - 140'000 + 10% Bonus", want: SalaryRange{120000, 140000, "CHF", "year"}, ok: true},
		{in: "CHF 105'000 bei 100% Pensum", want: SalaryRange{105000, 105000, "CHF", "year"}, ok: true},
		{in: "de 90 000 à 110 000 CHF brut par an", want: SalaryRange{90000, 110000, "CHF", "year"}, ok: true},
		{in: "CHF120'000", want: SalaryRange{120000, 120000, "CHF", "year"}, ok: true},
		// k notation; without a currency marker the currency stays unknown.
		{in: "100k–120k", want: SalaryRange{100000, 120000, "", "year"}, ok: true},
		{in: "CHF 120-140k", want: SalaryRange{120000, 140000, "CHF", "year"}, ok: true},
		{in: "CHF 95K p.a.", want: SalaryRange{95000, 95000, "CHF", "year"}, ok: true},
		// Open ranges.
		{in: "Starting at CHF 80,000 a year", want: SalaryRange{80000, 0, "CHF", "year"}, ok: true},
		{in: "ab CHF 100'000", want: SalaryRange{100000, 0, "CHF", "year"}, ok: true},
		{in: "bis zu CHF 140'000 jährlich", want: SalaryRange{0, 140000, "CHF", "year"}, ok: true},
		// Monthly: ×12, ×13 with a 13th monthly salary (in the text or in the benefits).
		{in: "CHF 8'500 pro Monat x13", want: SalaryRange{110500, 110500, "CHF", "month"}, ok: true},
		{in: "CHF 7'000 - 8'000 pro Monat", want: SalaryRange{84000, 96000, "CHF", "month"}, ok: true},
		{in: "CHF 7'000 - 8'000 pro Monat", benefits: []string{"13th month salary"}, want: SalaryRange{91000, 104000, "CHF", "month"}, ok: true},
		{in: "CHF 6'500.– monatlich (13 Monatslöhne)", want: SalaryRange{84500, 84500, "CHF", "month"}, ok: true},
		{in: "CHF 6'500 x 13", want: SalaryRange{84500, 84500, "CHF", "month"}, ok: true}, // the factor makes it monthly
		{in: "13 x 7'000", want: SalaryRange{91000, 91000, "CHF", "month"}, ok: true},
		{in: "7'500 - 8'200", want: SalaryRange{90000, 98400, "CHF", "month"}, ok: true}, // no period: monthly by size
		{in: "EUR 3,800,- (KV) gross per month", want: SalaryRange{45600, 45600, "EUR", "month"}, ok: true},
		// Hourly and daily rates.
		{in: "CHF 45.50 pro Stunde", want: SalaryRange{94640, 94640, "CHF", "hour"}, ok: true},
		{in: "CHF 110-130/h", want: SalaryRange{228800, 270400, "CHF", "hour"}, ok: true},
		{in: "Tagessatz CHF 900 - 1'100", want: SalaryRange{234000, 286000, "CHF", "day"}, ok: true},
		// Other currencies are kept, never converted.
		{in: "EUR 60.000 - 75.000 p.a.", want: SalaryRange{60000, 75000, "EUR", "year"}, ok: true},
		{in: "$150,000 - $180,000 per year", want: SalaryRange{150000, 180000, "USD", "year"}, ok: true},

		// Rejected: no amount, net amounts, bonuses, bare numbers, ambiguous or implausible values.
		{in: "nach Vereinbarung"},
		{in: "Attractive pay and good benefits"},
		{in: "Selon expérience"},
		{in: "13th salary and a yearly bonus"},
		{in: "80-100%"},
		{in: "Gehaltsklasse nach kantonalen Richtlinien 18"},
		{in: "6000 - 6500 Swiss Francs per month (net of tax)"},
		{in: "CHF 7'000 netto pro Monat"},
		{in: "Nettolohn CHF 6'000 monatlich"},
		{in: "Bonus bis CHF 20'000"},
		{in: "Variable Vergütung CHF 30'000 p.a."},
		{in: "Prämie: 15'000"},
		{in: "8001 Zürich"},                                // a postcode
		{in: "Referenz 4512"},                              // a reference number
		{in: "ID 12345"},                                   // an ID
		{in: "100000-120000"},                              // bare numbers without currency, period or separator
		{in: "CHF 12'000 per year"},                        // below 20'000 a year
		{in: "CHF 650'000"},                                // above 500'000 a year
		{in: "CHF 120'000 pro Monat"},                      // 1.44 million a year
		{in: "CHF 8'000 per month (CHF 104'000 per year)"}, // two periods
		{in: "CHF 90'000, EUR 80'000"},                     // two currencies
		{in: "CHF 90'000 / 100'000 / 110'000"},             // three amounts
		{in: "CHF 90'000 plus 10'000 Bonus"},               // two amounts without a joint
		{in: "45"},                                         // too small for a year or a month
		{in: "Salary review in 2025"},                      // a year is no amount
		{in: ""},
	}
	if len(cases) < 25 {
		t.Fatalf("only %d cases", len(cases))
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := ParseSalary(tc.in, tc.benefits)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAnnualSalary(t *testing.T) {
	got, ok := AnnualSalary(9000, 8000, "chf", "Monthly", true)
	assert.True(t, ok)
	assert.Equal(t, SalaryRange{104000, 117000, "CHF", "month"}, got, "swapped bounds are ordered, month x13")

	got, ok = AnnualSalary(100000, 0, "XYZ", "", false)
	assert.True(t, ok)
	assert.Equal(t, SalaryRange{100000, 0, "", "year"}, got, "an unknown currency is dropped, the amount kept")

	for _, bad := range [][2]float64{{0, 0}, {-1, 100000}, {100000, 600000}, {500, 0}} {
		_, ok := AnnualSalary(bad[0], bad[1], "CHF", "", false)
		assert.False(t, ok, "%v", bad)
	}
}

func TestAmountsIn(t *testing.T) {
	assert.Equal(t, []float64{120, 120000, 140000}, AmountsIn("CHF 120-140k"))
	assert.Equal(t, []float64{8500, 110000.5}, AmountsIn("CHF 8'500.– und 110’000.50, Start 2026"))
	assert.Empty(t, AmountsIn("Team KV2, Saison 2026"))
}

func TestIsNetSalary(t *testing.T) {
	for _, s := range []string{"netto", "Nettolohn", "Nettogehalt CHF 6'000", "CHF 6'000 net", "net of tax", "nach Abzug"} {
		assert.True(t, IsNetSalary(s), s)
	}
	for _, s := range []string{"Internet", "Brutto", "CHF 100'000 gross", "network"} {
		assert.False(t, IsNetSalary(s), s)
	}
}

func TestHasThirteenthSalary(t *testing.T) {
	for _, s := range []string{"13. Monatslohn", "13th month salary", "13e salaire", "x13", "13 x CHF 8'000", "13 Monatsgehälter"} {
		assert.True(t, HasThirteenthSalary(s), s)
	}
	for _, s := range []string{"CHF 8'513 monthly", "x12", "", "CHF 113'000"} {
		assert.False(t, HasThirteenthSalary(s), s)
	}
}

func TestSetSalary(t *testing.T) {
	var job models.Job
	SetSalary(&job, SalaryRange{90000, 110000, "CHF", "year"}, SalarySourceParsed)
	assert.Equal(t, 90000, job.SalaryMin)
	assert.Equal(t, 110000, job.SalaryMax)
	assert.Equal(t, "CHF", job.SalaryCurrency)
	assert.Equal(t, "year", job.SalaryPeriod)
	assert.Equal(t, "parsed", job.SalarySource)
}

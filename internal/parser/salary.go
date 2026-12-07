package parser

import (
	"math"
	"regexp"
	"strconv"
	"strings"

	"job-scraper/internal/models"
)

// Periods a stated salary refers to (models.Job.SalaryPeriod).
const (
	SalaryPeriodYear  = "year"
	SalaryPeriodMonth = "month"
	SalaryPeriodDay   = "day"
	SalaryPeriodHour  = "hour"
)

// SalaryPeriods are the canonical periods, e.g. for an output schema.
var SalaryPeriods = []string{SalaryPeriodYear, SalaryPeriodMonth, SalaryPeriodDay, SalaryPeriodHour}

// SalaryCurrencies are the ISO codes a salary currency is recognised as. Amounts are
// never converted: an EUR salary stays an EUR salary.
var SalaryCurrencies = []string{"CHF", "EUR", "USD", "GBP"}

// Where the structured salary of a job comes from (models.Job.SalarySource), in order
// of precedence.
const (
	// SalarySourcePortal: structured salary fields of the portal's source data. The
	// JobCloud detail data has none today; the value is reserved for a portal that has.
	SalarySourcePortal = "source"
	// SalarySourceLLM: the amounts, currency and period the LLM read from the posting.
	SalarySourceLLM = "llm"
	// SalarySourceParsed: ParseSalary on the salary free text.
	SalarySourceParsed = "parsed"
)

// Assumptions of the annual salary (see AnnualSalary).
const (
	// MinAnnualSalary and MaxAnnualSalary bound a plausible gross salary per year at
	// 100 %; a range with a bound outside is dropped as a misreading (a workload, a
	// salary class, a monthly amount marked as yearly, ...).
	MinAnnualSalary = 20_000
	MaxAnnualSalary = 500_000
	// HoursPerYear converts an hourly rate: 40 hours a week, 52 weeks (paid holidays
	// included, as in a Swiss hourly wage with holiday pay).
	HoursPerYear = 2080
	// DaysPerYear converts a daily rate: 5 days a week, 52 weeks (= HoursPerYear / 8).
	DaysPerYear = 260
	// monthsPerYear converts a monthly salary; 13 if a 13th monthly salary is stated.
	monthsPerYear = 12
	// minMonthlyAmount: without a stated period, amounts from here up to
	// MinAnnualSalary count as monthly, smaller ones are dropped as ambiguous.
	minMonthlyAmount = 1_000
)

// SalaryRange is a structured salary: gross amounts per year in Currency ("" =
// unknown), 0 = bound unknown, and the period the original amounts were stated in.
type SalaryRange struct {
	Min, Max int
	Currency string
	Period   string
}

// SetSalary stores r as the structured salary of job, from source.
func SetSalary(job *models.Job, r SalaryRange, source string) {
	job.SalaryMin, job.SalaryMax = r.Min, r.Max
	job.SalaryCurrency, job.SalaryPeriod = r.Currency, r.Period
	job.SalarySource = source
}

// thirteenthSalary matches a stated 13th monthly salary: "13. Monatslohn", "13th month
// salary", "13e salaire", "13 Monatslöhne", "x13", "13 x". monthFactor matches the
// factor "x 12". Both are removed before amounts are read.
var (
	thirteenthSalary = regexp.MustCompile(`(?i)(?:^|[^\d'’.,])13\s*(?:\.|th|e|ème|eme)?\s*(?:monatsl[oö]hne?|monatsgeh[aä]lt(?:er)?|monatssalär|monthly|month|salaires?|salary|salaries|gehalt|lohn)|(?:^|[^\d'’.,])13\s*[x×]|[x×]\s*13\b`) //nolint:misspell // French "salaires"
	monthFactor      = regexp.MustCompile(`(?i)(?:^|[^\d'’.,])12\s*[x×]|[x×]\s*12\b`)
)

// HasThirteenthSalary reports whether any of texts states a 13th monthly salary.
func HasThirteenthSalary(texts ...string) bool {
	for _, t := range texts {
		if thirteenthSalary.MatchString(t) {
			return true
		}
	}
	return false
}

// netSalary marks a net amount (also in compounds such as "Nettolohn"): the structured
// salary is gross.
var netSalary = regexp.MustCompile(`(?i)\bnetto\w*|\bnet\b|net of tax|nach abzug`)

// IsNetSalary reports whether text states a net amount.
func IsNetSalary(text string) bool { return netSalary.MatchString(text) }

// salaryFactor is a monthly factor such as "x13", "13 x" or "12x": the amount is monthly.
var salaryFactor = regexp.MustCompile(`(?i)(?:^|[^\d'’.,])1[23]\s*[x×]|[x×]\s*1[23]\b`)

// bonusWord marks a bonus or variable pay; an amount after it is no base salary.
var bonusWord = regexp.MustCompile(`bonus|prämie|praemie|\bvariable?\b|provision|commission|gratifikation|incentive`)

// percentage is a workload such as "80-100%" or "100 %", never an amount; group 1 is
// the character before it, which is kept.
var percentage = regexp.MustCompile(`(^|[^\d'’.,])\d+(?:[.,]\d+)?\s*(?:(?:[-–—]|bis|to)\s*\d+(?:[.,]\d+)?\s*)?%`)

// Period keywords (German, English, French), checked on the lower-cased text.
var salaryPeriodPatterns = []struct {
	period string
	re     *regexp.Regexp
}{
	{SalaryPeriodYear, regexp.MustCompile(`pro jahr|im jahr|jährlich|jaehrlich|jahreslohn|jahresgehalt|jahressalär|jahresbrutto|per year|a year|per annum|p\.\s?a\.|annual|yearly|/\s*(?:jahr|year|an|yr|a)\b|par an|annuel|brut par an`)},
	{SalaryPeriodMonth, regexp.MustCompile(`pro monat|im monat|monatlich|monatslohn|monatsgehalt|monatssalär|per month|a month|monthly|/\s*(?:monat|month|mois|mt|mo)\b|p\.\s?m\.|par mois|mensuel`)},
	{SalaryPeriodDay, regexp.MustCompile(`pro tag|per day|a day|daily|tagessatz|tageslohn|/\s*(?:tag|day|jour|d)\b|par jour|journalier`)},
	{SalaryPeriodHour, regexp.MustCompile(`pro stunde|per hour|an hour|hourly|stundenlohn|stundensatz|/\s*(?:std|stunde|hour|hr|h|heure)\b|par heure|de l'heure|salaire horaire|taux horaire`)},
}

// Currency keywords, checked on the lower-cased text.
var salaryCurrencyPatterns = []struct {
	code string
	re   *regexp.Regexp
}{
	{"CHF", regexp.MustCompile(`\bchf\b|\bsfr\b|\bfr\.|\bfrs?\b|franken|francs?\b`)},
	{"EUR", regexp.MustCompile(`\beur\b|€|\beuros?\b`)},
	{"USD", regexp.MustCompile(`\busd\b|us\$|\$`)},
	{"GBP", regexp.MustCompile(`\bgbp\b|£`)},
}

// salaryAmount is one amount: with thousands separators (' ’ , . or a space) or plain
// digits, an optional fraction (".50", ".–" as in "8'500.–") and an optional "k".
var salaryAmount = regexp.MustCompile(`(\d{1,3}(?:(?:'|’|,|\.| )\d{3})+|\d+)(?:[.,](\d{1,2}|[-–]{1,2}))?(\s?(?:k|tsd\.?|'000|’000)\b)?`)

// swissSeparator is the Swiss thousands separator; an amount written with it is CHF.
var swissSeparator = regexp.MustCompile(`\d['’]\d{3}`)

// rangeJoint is the text between the two amounts of a range: a dash or a word, maybe
// with the currency repeated.
var rangeJoint = regexp.MustCompile(`^\s*(?:chf|fr\.|eur|€|usd|\$)?\s*(?:-|–|—|bis|to|and|und|et|à|a)\s*(?:chf|fr\.|eur|€|usd|\$)?\s*$`)

// Words before a single amount that make it a lower or an upper bound.
var (
	lowerBoundWord = regexp.MustCompile(`(?:\bab|\bfrom|\bdès|\bdes|à partir de|\bmin(?:\.|imum)?|\bmindestens|starting at|\bat least)\s*(?:chf|fr\.|eur|€|usd|\$)?\s*$`)
	upperBoundWord = regexp.MustCompile(`(?:\bbis(?: zu)?|\bup to|jusqu'à|jusqu’à|\bmax(?:\.|imal|imum)?|\bhöchstens)\s*(?:chf|fr\.|eur|€|usd|\$)?\s*$`)
)

// amount is one amount found in a salary text.
type amount struct {
	value      float64
	start, end int
	thousands  bool // written with a "k" or "'000"
	separated  bool // written with a thousands separator or a fraction
}

// ParseSalary reads a structured salary from the free text of a salary field such as
// "120000-160000 CHF", "CHF 8'500 pro Monat x13", "100k–120k" or "ab CHF 95'000". It
// is deterministic and conservative: anything it cannot read unambiguously yields
// false, never a guess. benefits are only searched for a 13th monthly salary.
//
// Rules (see also AnnualSalary for the conversion to a year):
//   - one amount, or two joined by -, –, bis, to, and, à (a range); "ab"/"from" make a
//     single amount the lower bound, "bis"/"up to" the upper one; more amounts, or two
//     without a joint, are ambiguous;
//   - thousands separators ' ’ , . and space; "k" (on one bound of a range it applies
//     to both); percentages (workload) and years (1950-2100) are no amounts;
//   - net amounts are dropped: the structured salary is gross;
//   - the currency is read from CHF/Fr./Franken, EUR/€, USD/$, GBP/£; an amount with
//     the Swiss separator ' counts as CHF; otherwise it stays unknown ("");
//   - the period from words such as "pro Monat", "per year", "/h"; several different
//     periods are ambiguous; without one, amounts of at least MinAnnualSalary are
//     yearly and amounts from 1'000 below it monthly.
func ParseSalary(text string, benefits []string) (SalaryRange, bool) {
	s := strings.ToLower(strings.Join(strings.Fields(strings.NewReplacer(" ", " ", " ", " ", " ", " ").Replace(text)), " "))
	if s == "" || netSalary.MatchString(s) {
		return SalaryRange{}, false
	}
	thirteenth := HasThirteenthSalary(append([]string{s}, benefits...)...)
	factor := salaryFactor.MatchString(s)
	s = thirteenthSalary.ReplaceAllString(s, " ")
	s = monthFactor.ReplaceAllString(s, " ")
	s = percentage.ReplaceAllString(s, "$1 ")

	period := ""
	for _, p := range salaryPeriodPatterns {
		if p.re.MatchString(s) {
			if period != "" {
				return SalaryRange{}, false // e.g. a monthly and a yearly figure
			}
			period = p.period
		}
	}
	currency := ""
	for _, c := range salaryCurrencyPatterns {
		if c.re.MatchString(s) {
			if currency != "" {
				return SalaryRange{}, false
			}
			currency = c.code
		}
	}
	if currency == "" && swissSeparator.MatchString(s) {
		currency = "CHF"
	}
	if period == "" && factor {
		period = SalaryPeriodMonth // "CHF 6'500 x 13"
	}

	amounts := findAmounts(s)
	if len(amounts) == 0 || bonusWord.MatchString(s[:amounts[0].start]) {
		return SalaryRange{}, false // no amount, or only a bonus ("Bonus bis CHF 20'000")
	}
	if currency == "" && period == "" && !formatted(amounts) {
		return SalaryRange{}, false // a bare number: a postcode, a reference, an ID
	}
	var lo, hi float64
	switch len(amounts) {
	case 1:
		a := amounts[0]
		before := s[:a.start]
		switch {
		case lowerBoundWord.MatchString(before):
			lo = a.value
		case upperBoundWord.MatchString(before):
			hi = a.value
		default:
			lo, hi = a.value, a.value
		}
	case 2:
		if !rangeJoint.MatchString(s[amounts[0].end:amounts[1].start]) {
			return SalaryRange{}, false
		}
		lo, hi = amounts[0].value, amounts[1].value
		// "120-140k": the k of the upper bound applies to the lower one as well.
		if amounts[1].thousands && !amounts[0].thousands && lo < 1000 {
			lo *= 1000
		}
	default:
		return SalaryRange{}, false
	}
	return AnnualSalary(lo, hi, currency, period, thirteenth)
}

// findAmounts returns the amounts of s, without years and amounts glued to a letter
// (as in "KV2" or "Stufe18").
func findAmounts(s string) []amount {
	var out []amount
	for _, m := range salaryAmount.FindAllStringSubmatchIndex(s, -1) {
		if m[0] > 0 && isLetterByte(s[m[0]-1]) && !currencyBefore.MatchString(s[:m[0]]) {
			continue
		}
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, s[m[2]:m[3]])
		v, err := strconv.ParseFloat(digits, 64)
		if err != nil {
			continue
		}
		a := amount{value: v, start: m[0], end: m[1], separated: len(digits) != m[3]-m[2]}
		if m[4] >= 0 {
			if frac := s[m[4]:m[5]]; frac[0] >= '0' && frac[0] <= '9' {
				f, _ := strconv.ParseFloat("0."+frac, 64)
				a.value += f
			}
			a.separated = true
		}
		if m[6] >= 0 {
			a.value *= 1000
			a.thousands = true
		}
		if !a.separated && !a.thousands && a.value >= 1950 && a.value <= 2100 {
			continue // a year
		}
		out = append(out, a)
	}
	return out
}

// currencyBefore matches a currency glued to the amount after it, as in "CHF120'000".
var currencyBefore = regexp.MustCompile(`(?:chf|sfr|fr|eur|usd|gbp)$`)

// formatted reports whether any amount is written like money: with a thousands
// separator, a fraction or a "k".
func formatted(amounts []amount) bool {
	for _, a := range amounts {
		if a.separated || a.thousands {
			return true
		}
	}
	return false
}

// AmountsIn returns the amounts written in text (lower-cased first): with thousands
// separators, fractions and "k" resolved, and in a range such as "120-140k" the lower
// bound scaled as well (120'000). Years (1950-2100) and numbers glued to a letter are
// left out. It is used to check that an amount the LLM reports appears in the posting.
func AmountsIn(text string) []float64 {
	s := strings.ToLower(strings.NewReplacer("\u00a0", " ", "\u202f", " ", "\u2009", " ").Replace(text))
	found := findAmounts(s)
	out := make([]float64, 0, len(found)+1)
	for i, a := range found {
		out = append(out, a.value)
		if i+1 < len(found) && found[i+1].thousands && !a.thousands && a.value < 1000 &&
			rangeJoint.MatchString(s[a.end:found[i+1].start]) {
			out = append(out, a.value*1000)
		}
	}
	return out
}

func isLetterByte(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

// AnnualSalary converts amounts stated per period into gross amounts per year (0 =
// bound not stated) and checks them:
//   - year ×1, month ×12 (×13 with a 13th monthly salary), day ×DaysPerYear, hour
//     ×HoursPerYear; without a period amounts of at least MinAnnualSalary are yearly,
//     those from 1'000 below monthly, smaller ones ambiguous;
//   - every stated bound must lie within MinAnnualSalary..MaxAnnualSalary, else the
//     whole salary is dropped; swapped bounds are put in order;
//   - currency is upper-cased and kept only if it is one of SalaryCurrencies; amounts
//     are never converted.
func AnnualSalary(lo, hi float64, currency, period string, thirteenth bool) (SalaryRange, bool) {
	if lo < 0 || hi < 0 || (lo == 0 && hi == 0) || math.IsNaN(lo) || math.IsNaN(hi) {
		return SalaryRange{}, false
	}
	if lo > 0 && hi > 0 && lo > hi {
		lo, hi = hi, lo
	}
	period = NormalizeSalaryPeriod(period)
	if period == "" {
		ref := math.Max(lo, hi)
		switch {
		case ref >= MinAnnualSalary:
			period = SalaryPeriodYear
		case ref >= minMonthlyAmount:
			period = SalaryPeriodMonth
		default:
			return SalaryRange{}, false
		}
	}
	factor := 1.0
	switch period {
	case SalaryPeriodMonth:
		factor = monthsPerYear
		if thirteenth {
			factor = monthsPerYear + 1
		}
	case SalaryPeriodDay:
		factor = DaysPerYear
	case SalaryPeriodHour:
		factor = HoursPerYear
	}
	r := SalaryRange{
		Min:      int(math.Round(lo * factor)),
		Max:      int(math.Round(hi * factor)),
		Currency: normalizeCurrency(currency),
		Period:   period,
	}
	for _, v := range []int{r.Min, r.Max} {
		if v != 0 && (v < MinAnnualSalary || v > MaxAnnualSalary) {
			return SalaryRange{}, false
		}
	}
	return r, true
}

// NormalizeSalaryPeriod maps "Year", "monthly", "hourly", "annual" etc. to one of
// SalaryPeriods; anything else yields "".
func NormalizeSalaryPeriod(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "year", "yearly", "annual", "annually", "per year", "jahr", "a", "y":
		return SalaryPeriodYear
	case "month", "monthly", "per month", "monat", "m":
		return SalaryPeriodMonth
	case "day", "daily", "per day", "tag", "d":
		return SalaryPeriodDay
	case "hour", "hourly", "per hour", "stunde", "h":
		return SalaryPeriodHour
	}
	return ""
}

func normalizeCurrency(c string) string {
	c = strings.ToUpper(strings.TrimSpace(c))
	switch c {
	case "FR.", "SFR", "SFR.", "FRANKEN":
		c = "CHF"
	case "€":
		c = "EUR"
	}
	for _, known := range SalaryCurrencies {
		if c == known {
			return c
		}
	}
	return ""
}

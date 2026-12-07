package config

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"job-scraper/internal/models"
	"job-scraper/internal/parser"

	"github.com/spf13/viper"
)

// AlertProfile is a saved search (alerts.profiles): newly saved jobs that match it are
// reported to the alert channels (see internal/alerts). The values are validated and
// normalised: scraper keys and work models in lower case, categories in upper case.
// Every list but MustSkills matches if any of its entries matches; an empty list does
// not filter.
type AlertProfile struct {
	Name string
	// Scrapers are scraper keys from scrapers.* (the job's source).
	Scrapers []string
	// Categories are models.ValidJobCategories; the job needs one of them.
	Categories []string
	// MustSkills must all be among the job's skills (mustSkills or optionalSkills),
	// AnySkills at least one; both compared by canonical skill name (synonyms count).
	MustSkills []string
	AnySkills  []string
	// Locations are substrings of the job's location (case and accents ignored).
	Locations []string
	// WorkModels are parser.WorkModels (onsite, hybrid, remote).
	WorkModels []string
	// SalaryMinCHF is the least yearly CHF salary (upper bound of the job's structured
	// salary); 0 = no salary filter. Jobs without a structured CHF salary only match
	// with IncludeWithoutSalary.
	SalaryMinCHF         int
	IncludeWithoutSalary bool
	// ExperienceMax is the most years of experience the job may ask for (nil = no
	// filter); a job that states none (0) always passes.
	ExperienceMax *int
	// Keywords are substrings of the job's title (case and accents ignored).
	Keywords []string
}

// AlertsConfig configures the job alerts. Without profiles or without a channel no
// alert is sent.
type AlertsConfig struct {
	Profiles []AlertProfile
}

// Bounds of the profile values.
const (
	maxExperienceYears = 50
	maxSalaryCHF       = parser.MaxAnnualSalary
)

// profileNameRe restricts profile names: they become a Prometheus label and a key of
// the alerts_sent collection.
var profileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// profileKeys are the keys of a profile, in lower case (YAML keys are compared without
// case: viper may lower-case them).
var profileKeys = []string{
	"name", "scrapers", "categories", "mustskills", "anyskills", "locations", "workmodel",
	"salaryminchf", "includewithoutsalary", "experiencemax", "keywords",
}

// keyNames are the documented spellings of the profile keys, for error messages.
var keyNames = map[string]string{
	"mustskills": "mustSkills", "anyskills": "anySkills", "workmodel": "workModel",
	"salaryminchf": "salaryMinCHF", "includewithoutsalary": "includeWithoutSalary",
	"experiencemax": "experienceMax",
}

// keyName is the documented spelling of a lower-case profile key.
func keyName(key string) string {
	if n, ok := keyNames[key]; ok {
		return n
	}
	return key
}

// loadAlertProfiles reads alerts.profiles, a list of profiles; scrapers are the
// configured scraper keys a profile may name.
func loadAlertProfiles(v *viper.Viper, scrapers map[string]*ScraperConfig) ([]AlertProfile, error) {
	raw := v.Get("alerts.profiles")
	if raw == nil {
		return nil, nil
	}
	if s, ok := raw.(string); ok && strings.TrimSpace(s) == "" {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("alerts.profiles must be a list of profiles, got %T", raw)
	}
	profiles := make([]AlertProfile, 0, len(list))
	names := map[string]bool{}
	for i, item := range list {
		p, err := parseAlertProfile(item, scrapers)
		if err != nil {
			return nil, fmt.Errorf("alerts.profiles[%d]: %w", i, err)
		}
		key := strings.ToLower(p.Name)
		if names[key] {
			return nil, fmt.Errorf("alerts.profiles[%d]: duplicate name %q", i, p.Name)
		}
		names[key] = true
		profiles = append(profiles, p)
	}
	return profiles, nil
}

func parseAlertProfile(item any, scrapers map[string]*ScraperConfig) (AlertProfile, error) {
	fields, err := lowerKeys(item)
	if err != nil {
		return AlertProfile{}, err
	}
	for key := range fields {
		if !slices.Contains(profileKeys, key) {
			return AlertProfile{}, fmt.Errorf("unknown key %q (known: name, scrapers, categories, mustSkills, anySkills, "+
				"locations, workModel, salaryMinCHF, includeWithoutSalary, experienceMax, keywords)", key)
		}
	}

	var p AlertProfile
	name, err := stringValue(fields, "name")
	if err != nil {
		return p, err
	}
	if !profileNameRe.MatchString(name) {
		return p, fmt.Errorf("name %q must be 1-64 characters of letters, digits, '_', '.' or '-'", name)
	}
	p.Name = name
	wrap := func(err error) error { return fmt.Errorf("profile %q: %w", name, err) }

	lists := []struct {
		key string
		dst *[]string
	}{
		{"scrapers", &p.Scrapers}, {"categories", &p.Categories}, {"mustskills", &p.MustSkills},
		{"anyskills", &p.AnySkills}, {"locations", &p.Locations}, {"workmodel", &p.WorkModels},
		{"keywords", &p.Keywords},
	}
	for _, l := range lists {
		if *l.dst, err = stringList(fields, l.key); err != nil {
			return p, wrap(err)
		}
	}

	for i, s := range p.Scrapers {
		p.Scrapers[i] = strings.ToLower(s)
		if scrapers[p.Scrapers[i]] == nil {
			return p, wrap(fmt.Errorf("scrapers: unknown scraper %q (configured: %s)", s, scraperKeys(scrapers)))
		}
	}
	for i, c := range p.Categories {
		p.Categories[i] = strings.ToUpper(c)
		if !models.IsValidJobCategory(p.Categories[i]) {
			return p, wrap(fmt.Errorf("categories: unknown category %q (see models.ValidJobCategories, e.g. SOFTWARE_DEVELOPER)", c))
		}
	}
	for i, w := range p.WorkModels {
		p.WorkModels[i] = strings.ToLower(w)
		if !slices.Contains(parser.WorkModels, p.WorkModels[i]) {
			return p, wrap(fmt.Errorf("workModel: unknown value %q (use %s)", w, strings.Join(parser.WorkModels, ", ")))
		}
	}

	if p.SalaryMinCHF, err = intValue(fields, "salaryminchf"); err != nil {
		return p, wrap(err)
	}
	if p.SalaryMinCHF < 0 || p.SalaryMinCHF > maxSalaryCHF {
		return p, wrap(fmt.Errorf("salaryMinCHF must be between 0 and %d (CHF per year), got %d", maxSalaryCHF, p.SalaryMinCHF))
	}
	if p.IncludeWithoutSalary, err = boolValue(fields, "includewithoutsalary"); err != nil {
		return p, wrap(err)
	}
	if p.IncludeWithoutSalary && p.SalaryMinCHF == 0 {
		return p, wrap(fmt.Errorf("includeWithoutSalary needs salaryMinCHF"))
	}
	if _, set := fields["experiencemax"]; set {
		n, err := intValue(fields, "experiencemax")
		if err != nil {
			return p, wrap(err)
		}
		if n < 0 || n > maxExperienceYears {
			return p, wrap(fmt.Errorf("experienceMax must be between 0 and %d years, got %d", maxExperienceYears, n))
		}
		p.ExperienceMax = &n
	}

	if len(p.Scrapers)+len(p.Categories)+len(p.MustSkills)+len(p.AnySkills)+len(p.Locations)+
		len(p.WorkModels)+len(p.Keywords) == 0 && p.SalaryMinCHF == 0 && p.ExperienceMax == nil {
		return p, wrap(fmt.Errorf("needs at least one criterion, or it would match every job"))
	}
	return p, nil
}

func scraperKeys(scrapers map[string]*ScraperConfig) string {
	keys := make([]string, 0, len(scrapers))
	for k := range scrapers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// lowerKeys returns the map of a YAML mapping with its keys in lower case.
func lowerKeys(item any) (map[string]any, error) {
	out := map[string]any{}
	switch m := item.(type) {
	case map[string]any:
		for k, v := range m {
			out[strings.ToLower(k)] = v
		}
	case map[any]any:
		for k, v := range m {
			out[strings.ToLower(fmt.Sprint(k))] = v
		}
	default:
		return nil, fmt.Errorf("a profile must be a mapping (name: ..., categories: [...]), got %T", item)
	}
	return out, nil
}

func stringValue(fields map[string]any, key string) (string, error) {
	switch v := fields[key].(type) {
	case nil:
		return "", fmt.Errorf("%s is required", keyName(key))
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return "", fmt.Errorf("%s is required", keyName(key))
		}
		return s, nil
	default:
		return "", fmt.Errorf("%s must be a string, got %T", keyName(key), v)
	}
}

// stringList reads a list of strings; a single string counts as a list of one. Empty
// entries are dropped, duplicates (ignoring case) kept once.
func stringList(fields map[string]any, key string) ([]string, error) {
	var items []any
	switch v := fields[key].(type) {
	case nil:
		return nil, nil
	case string:
		items = []any{v}
	case []any:
		items = v
	default:
		return nil, fmt.Errorf("%s must be a list of strings, got %T", keyName(key), v)
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s: entry %v must be a string", keyName(key), item)
		}
		s = strings.TrimSpace(s)
		if s == "" || seen[strings.ToLower(s)] {
			continue
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	return out, nil
}

func intValue(fields map[string]any, key string) (int, error) {
	switch v := fields[key].(type) {
	case nil:
		return 0, nil
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case uint64:
		return int(v), nil //nolint:gosec // G115: bounded by the callers' range checks
	case float64:
		if v != float64(int(v)) {
			return 0, fmt.Errorf("%s must be a whole number, got %v", keyName(key), v)
		}
		return int(v), nil
	default:
		return 0, fmt.Errorf("%s must be a whole number, got %v", keyName(key), v)
	}
}

func boolValue(fields map[string]any, key string) (bool, error) {
	switch v := fields[key].(type) {
	case nil:
		return false, nil
	case bool:
		return v, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %v", keyName(key), v)
	}
}

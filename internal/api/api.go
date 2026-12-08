package api

import (
	"net/http"
	"time"

	"job-scraper/internal/api/middleware"
	"job-scraper/internal/config"
	"job-scraper/internal/processor"
	"job-scraper/internal/scraper"
	"job-scraper/internal/services"
	"job-scraper/internal/storage"

	"github.com/gorilla/mux"
)

type API struct {
	router         *mux.Router
	scrapers       map[string]scraper.Scraper
	scraperConfigs map[string]*config.ScraperConfig
	token          string
	storage        storage.Storage
	processor      processor.JobProcessor
	scraperService *services.ScraperService
	jobStats       *services.JobStatsService
	devStats       *services.DevStatsService
	devTrends      *services.DevTrendsService
	listing        *services.ListingStatsService
	now            func() time.Time // clock for date windows; replaced in tests
}

// Options configures the API beyond its dependencies.
type Options struct {
	// Token, if not empty, must be sent as "Authorization: Bearer <token>" on every
	// state-changing request (POST, PUT, PATCH, DELETE). Empty = no auth.
	Token string
	// ScraperConfigs holds default_pages/max_pages per scraper name; a scraper without
	// an entry cannot be triggered over the API.
	ScraperConfigs map[string]*config.ScraperConfig
}

func NewAPI(
	scrapers map[string]scraper.Scraper,
	storage storage.Storage,
	processor processor.JobProcessor,
	scraperService *services.ScraperService,
	stats *services.StatsServices,
	opts Options,
) *API {
	api := &API{
		router:         mux.NewRouter(),
		scrapers:       scrapers,
		scraperConfigs: opts.ScraperConfigs,
		token:          opts.Token,
		storage:        storage,
		processor:      processor,
		scraperService: scraperService,
		now:            time.Now,
	}
	if stats != nil {
		api.jobStats, api.devStats, api.devTrends = stats.Jobs, stats.Dev, stats.Trends
		api.listing = stats.Listing
	}
	api.setupRoutes()
	return api
}

func (a *API) setupRoutes() {

	a.router.Use(middleware.ErrorHandler)
	setJSONFallbacks(a.router)

	// State-changing routes belong on v1Router: only there does requireToken apply.
	// The root router carries read-only routes such as /health.

	// Create a subrouter for v1
	v1Router := a.router.PathPrefix("/api/v1").Subrouter()
	// The subrouter needs its own fallbacks, else it answers with plain-text 404s.
	setJSONFallbacks(v1Router)

	// Middleware that sets the api version and metrics
	v1Router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			VersionMiddleware(next.ServeHTTP, "v1")(w, r)
		})
	})
	v1Router.Use(middleware.MetricsMiddleware)
	v1Router.Use(requireToken(a.token))

	// Scraper routes
	v1Router.HandleFunc("/scrape/{scraper}", a.handleScrape).Methods("POST")
	v1Router.HandleFunc("/scrapers/status", a.handleScrapersStatus).Methods("GET")

	// Job routes
	// Fixed segments must be registered before {param} siblings: gorilla/mux takes the first match.
	v1Router.HandleFunc("/jobs", a.getJobs).Methods("GET")
	v1Router.HandleFunc("/jobs/urls", a.getJobUrls).Methods("GET")
	v1Router.HandleFunc("/jobs/{id}", a.getJobByID).Methods("GET")

	// Statistics routes
	v1Router.HandleFunc("/stats/top-job-categories", a.getTopJobCategories).Methods("GET")
	v1Router.HandleFunc("/stats/avg-experience-by-category", a.getAvgExperienceByCategory).Methods("GET")
	v1Router.HandleFunc("/stats/remote-vs-onsite", a.getRemoteVsOnsite).Methods("GET")
	v1Router.HandleFunc("/stats/top-skills", a.getTopSkills).Methods("GET")
	v1Router.HandleFunc("/stats/top-optional-skills", a.getTopOptionalSkills).Methods("GET")
	v1Router.HandleFunc("/stats/benefits-by-company-size", a.getBenefitsByCompanySize).Methods("GET")
	v1Router.HandleFunc("/stats/avg-salary-by-education", a.getAvgSalaryByEducation).Methods("GET")
	v1Router.HandleFunc("/stats/job-postings-trend", a.getJobPostingsTrend).Methods("GET")
	v1Router.HandleFunc("/stats/languages-by-location", a.getLanguagesByLocation).Methods("GET")
	v1Router.HandleFunc("/stats/employment-types", a.getEmploymentTypes).Methods("GET")
	v1Router.HandleFunc("/stats/remote-work-by-category", a.getRemoteWorkByCategory).Methods("GET")
	v1Router.HandleFunc("/stats/technology-trends", a.getTechnologyTrends).Methods("GET")
	v1Router.HandleFunc("/stats/job-requirements-by-location", a.getJobRequirementsByLocation).Methods("GET")
	v1Router.HandleFunc("/stats/remote-vs-onsite-by-industry", a.getRemoteVsOnsiteByIndustry).Methods("GET")
	v1Router.HandleFunc("/stats/job-categories-by-company-size", a.getJobCategoriesByCompanySize).Methods("GET")
	v1Router.HandleFunc("/stats/skills-by-experience-level", a.getSkillsByExperienceLevel).Methods("GET")
	v1Router.HandleFunc("/stats/companies-by-size", a.getCompaniesBySize).Methods("GET")
	v1Router.HandleFunc("/stats/companies-by-size/{sizeType}", a.getCompaniesBySizeAndType).Methods("GET")
	v1Router.HandleFunc("/stats/company-size-distribution", a.getCompanySizeDistribution).Methods("GET")
	v1Router.HandleFunc("/stats/job-postings-per-day", a.getJobPostingsPerDay).Methods("GET")
	v1Router.HandleFunc("/stats/job-postings-per-month", a.getJobPostingsPerMonth).Methods("GET")
	v1Router.HandleFunc("/stats/job-postings-per-company", a.getJobPostingsPerCompany).Methods("GET")
	v1Router.HandleFunc("/stats/mustskills/{skill}", a.getMustSkillFrequencyPerDay).Methods("GET")
	v1Router.HandleFunc("/stats/optionalskills/{skill}", a.getOptionalSkillFrequencyPerDay).Methods("GET")
	v1Router.HandleFunc("/stats/job-categories-counts", a.getJobCategoryCounts).Methods("GET")
	v1Router.HandleFunc("/stats/location-count", a.getLocationCount).Methods("GET")
	v1Router.HandleFunc("/stats/new-postings-per-day", a.getNewPostingsPerDay).Methods("GET")
	v1Router.HandleFunc("/stats/listing-duration", a.getListingDuration).Methods("GET")
	v1Router.HandleFunc("/stats/active-jobs", a.getActiveJobs).Methods("GET")
	v1Router.HandleFunc("/stats/salary-bands", a.getSalaryBands).Methods("GET")
	v1Router.HandleFunc("/stats/salary-coverage", a.getSalaryCoverage).Methods("GET")

	// Dev / Architect focused stats (filtered role family + tech skill whitelist)
	v1Router.HandleFunc("/stats/dev/role-mix", a.getDevRoleMix).Methods("GET")
	v1Router.HandleFunc("/stats/dev/top-skills", a.getDevTopSkills).Methods("GET")
	v1Router.HandleFunc("/stats/dev/top-optional-skills", a.getDevTopOptionalSkills).Methods("GET")
	v1Router.HandleFunc("/stats/dev/remote-vs-onsite", a.getDevRemoteVsOnsite).Methods("GET")
	v1Router.HandleFunc("/stats/dev/remote-by-role", a.getDevRemoteByRole).Methods("GET")
	v1Router.HandleFunc("/stats/dev/postings-per-month", a.getDevPostingsPerMonth).Methods("GET")
	v1Router.HandleFunc("/stats/dev/postings-per-day", a.getDevPostingsPerDay).Methods("GET")
	v1Router.HandleFunc("/stats/dev/employers", a.getDevEmployers).Methods("GET")
	v1Router.HandleFunc("/stats/dev/by-metro", a.getDevJobsByMetro).Methods("GET")
	v1Router.HandleFunc("/stats/dev/languages-by-metro", a.getDevLanguagesByMetro).Methods("GET")
	v1Router.HandleFunc("/stats/dev/skills-by-metro", a.getDevSkillsByMetro).Methods("GET")
	v1Router.HandleFunc("/stats/dev/mustskills/{skill}", a.getDevMustSkillFrequencyPerDay).Methods("GET")

	// Trends + employee-relevant signals
	v1Router.HandleFunc("/stats/dev/skill-movers", a.getDevSkillMovers).Methods("GET")
	v1Router.HandleFunc("/stats/dev/skill-share-by-month", a.getDevSkillShareByMonth).Methods("GET")
	v1Router.HandleFunc("/stats/dev/skill-share/{skill}", a.getDevSkillShareForSkill).Methods("GET")
	v1Router.HandleFunc("/stats/dev/role-share-by-month", a.getDevRoleShareByMonth).Methods("GET")
	v1Router.HandleFunc("/stats/dev/remote-share-by-month", a.getDevRemoteShareByMonth).Methods("GET")
	v1Router.HandleFunc("/stats/dev/contract-share-by-month", a.getDevContractShareByMonth).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/summary", a.getDevCohortSummary).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/top-skills", a.getDevCohortTopSkills).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/remote", a.getDevCohortRemote).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/languages", a.getDevCohortLanguages).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/metros", a.getDevCohortMetros).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/employers", a.getDevCohortEmployers).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/employment-types", a.getDevCohortEmploymentTypes).Methods("GET")
	v1Router.HandleFunc("/stats/dev/cohort/{cohort}/experience", a.getDevCohortExperience).Methods("GET")

	a.router.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		respondJSON(w, map[string]string{"status": "healthy"})
	})
}

// setJSONFallbacks makes unknown paths and wrong methods answer with a JSON error.
func setJSONFallbacks(r *mux.Router) {
	r.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondError(w, "not found", http.StatusNotFound)
	})
	r.MethodNotAllowedHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondError(w, "method not allowed", http.StatusMethodNotAllowed)
	})
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.router.ServeHTTP(w, r)
}

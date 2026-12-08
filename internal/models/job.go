package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

type Job struct {
	ID             primitive.ObjectID `bson:"_id,omitempty" json:"id,omitempty"`
	URL            string             `bson:"url" json:"url"`                       // source API URL; unique, the dedup key
	Link           string             `bson:"link,omitempty" json:"link,omitempty"` // public posting page on the portal
	Title          string             `bson:"title" json:"title"`
	SourceTitle    string             `bson:"sourceTitle,omitempty" json:"sourceTitle,omitempty"` // title as published on the portal
	Description    string             `bson:"description" json:"description,omitempty"`           // omitted by GET /jobs (projection)
	Company        string             `bson:"company" json:"company"`
	Location       string             `bson:"location" json:"location"`
	EmploymentType string             `bson:"employmentType" json:"employmentType"`
	PostingDate    time.Time          `bson:"postingDate" json:"postingDate"`
	ExpirationDate time.Time          `bson:"expirationDate" json:"expirationDate"`
	IsActive       bool               `bson:"isActive" json:"isActive"`
	JobCategories  []string           `bson:"jobCategories" json:"jobCategories"`
	MustSkills     []string           `bson:"mustSkills" json:"mustSkills"`
	OptionalSkills []string           `bson:"optionalSkills" json:"optionalSkills"`
	Salary         string             `bson:"salary" json:"salary"` // free text as stated or read by the LLM
	// SalaryMin and SalaryMax are the structured salary derived from the posting: gross
	// per year (at 100 %) in SalaryCurrency, 0 = bound unknown (both 0: no structured
	// salary). SalaryCurrency is an ISO code (CHF, EUR, USD, GBP), empty if not
	// recognisable; amounts are never converted. SalaryPeriod is the period the original
	// amounts were stated in (year, month, day, hour). SalarySource says where the values
	// come from: source (portal data), llm or parsed (from Salary by internal/parser).
	SalaryMin         int      `bson:"salaryMin,omitempty" json:"salaryMin,omitempty"`
	SalaryMax         int      `bson:"salaryMax,omitempty" json:"salaryMax,omitempty"`
	SalaryCurrency    string   `bson:"salaryCurrency,omitempty" json:"salaryCurrency,omitempty"`
	SalaryPeriod      string   `bson:"salaryPeriod,omitempty" json:"salaryPeriod,omitempty"`
	SalarySource      string   `bson:"salarySource,omitempty" json:"salarySource,omitempty"`
	YearsOfExperience int      `bson:"yearsOfExperience" json:"yearsOfExperience"`
	EducationLevel    string   `bson:"educationLevel" json:"educationLevel"`
	Benefits          []string `bson:"benefits" json:"benefits"`
	CompanySize       int      `bson:"companySize" json:"companySize"`
	WorkCulture       string   `bson:"workCulture" json:"workCulture"`
	Remote            bool     `bson:"remote" json:"remote"` // true only for a fully remote job
	// WorkModel is onsite, hybrid or remote; empty for jobs processed before it existed.
	WorkModel string   `bson:"workModel,omitempty" json:"workModel,omitempty"`
	Languages []string `bson:"languages" json:"languages"`

	// Source is the key of the scraper that found the job (e.g. jobsch); empty for jobs
	// stored before it existed until backfill-seen derives it from the URL.
	Source string `bson:"source,omitempty" json:"source,omitempty"`
	// FirstSeen and LastSeen are when a scrape run first and last found the job among
	// its search hits (UTC). A run updates LastSeen of every known hit without fetching
	// its details again; the verify-listings command also sets LastSeen when the
	// portal still serves the job's detail URL. Nil for jobs stored before they existed
	// until backfill-seen fills them. Whether a job is still listed is derived from
	// LastSeen, DelistedAt and the config key listing_stale_after, not stored.
	FirstSeen *time.Time `bson:"firstSeen,omitempty" json:"firstSeen,omitempty"`
	LastSeen  *time.Time `bson:"lastSeen,omitempty" json:"lastSeen,omitempty"`
	// LastSeenPage is the search page (1 = first) on which the run that set LastSeen
	// found the job; 0 = unknown (also after verify-listings set LastSeen). A job last
	// seen near the end of the scraped pages may just have slid beyond them, so it does
	// not count as safely delisted.
	LastSeenPage int `bson:"lastSeenPage,omitempty" json:"lastSeenPage,omitempty"`
	// DelistedAt is set by the verify-listings command when the portal answered the
	// detail URL with 404 (the time of the check) or 410 (the end of its publication
	// end date) (UTC). The job then counts as delisted, unless LastSeen is later; a
	// scrape run that finds the job again removes it. Nil = not verified as delisted.
	DelistedAt *time.Time `bson:"delistedAt,omitempty" json:"delistedAt,omitempty"`

	// SourceData is the scraped source data as fetched (for JobCloud the full detail
	// JSON). It is never stored with the job or sent by the API; the scrape run keeps it
	// in job_sources (see JobSource) once the job is saved.
	SourceData string `bson:"-" json:"-"`
}

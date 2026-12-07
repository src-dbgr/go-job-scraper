package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

type Job struct {
	ID                primitive.ObjectID `bson:"_id,omitempty" json:"id,omitempty"`
	URL               string             `bson:"url" json:"url"`                       // source API URL; unique, the dedup key
	Link              string             `bson:"link,omitempty" json:"link,omitempty"` // public posting page on the portal
	Title             string             `bson:"title" json:"title"`
	SourceTitle       string             `bson:"sourceTitle,omitempty" json:"sourceTitle,omitempty"` // title as published on the portal
	Description       string             `bson:"description" json:"description,omitempty"`           // omitted by GET /jobs (projection)
	Company           string             `bson:"company" json:"company"`
	Location          string             `bson:"location" json:"location"`
	EmploymentType    string             `bson:"employmentType" json:"employmentType"`
	PostingDate       time.Time          `bson:"postingDate" json:"postingDate"`
	ExpirationDate    time.Time          `bson:"expirationDate" json:"expirationDate"`
	IsActive          bool               `bson:"isActive" json:"isActive"`
	JobCategories     []string           `bson:"jobCategories" json:"jobCategories"`
	MustSkills        []string           `bson:"mustSkills" json:"mustSkills"`
	OptionalSkills    []string           `bson:"optionalSkills" json:"optionalSkills"`
	Salary            string             `bson:"salary" json:"salary"`
	YearsOfExperience int                `bson:"yearsOfExperience" json:"yearsOfExperience"`
	EducationLevel    string             `bson:"educationLevel" json:"educationLevel"`
	Benefits          []string           `bson:"benefits" json:"benefits"`
	CompanySize       int                `bson:"companySize" json:"companySize"`
	WorkCulture       string             `bson:"workCulture" json:"workCulture"`
	Remote            bool               `bson:"remote" json:"remote"` // true only for a fully remote job
	// WorkModel is onsite, hybrid or remote; empty for jobs processed before it existed.
	WorkModel string   `bson:"workModel,omitempty" json:"workModel,omitempty"`
	Languages []string `bson:"languages" json:"languages"`

	// SourceData is the scraped source data as fetched (for JobCloud the full detail
	// JSON). It is never stored with the job or sent by the API; the scrape run keeps it
	// in job_sources (see JobSource) once the job is saved.
	SourceData string `bson:"-" json:"-"`
}

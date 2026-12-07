package models

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// JobSource is the source data a stored job was structured from, kept in its own
// collection (job_sources, one document per URL) so the job can be processed again
// later (new model, prompt or input builder) without fetching it from the portal again.
// It is not part of the job documents, so /jobs responses do not grow.
type JobSource struct {
	URL    string `bson:"url"`            // the job's source API URL, as in Job.URL
	Link   string `bson:"link,omitempty"` // public posting page, as in Job.Link
	Source string `bson:"source"`         // scraper key from the config, e.g. jobsch
	// FetchedAt is when the detail data was fetched (UTC).
	FetchedAt time.Time `bson:"fetchedAt"`
	// Hash is the hex SHA-256 of Data, e.g. to see whether a posting changed.
	Hash string `bson:"hash"`
	// Data is the source data as fetched, unshortened (for JobCloud the full detail
	// JSON); MongoDB compresses it on disk.
	Data string `bson:"data"`
}

// NewJobSource returns the source record of a scraped job: its SourceData, or its
// Description if a scraper sets no SourceData. fetchedAt is stored in UTC.
func NewJobSource(job Job, source string, fetchedAt time.Time) JobSource {
	data := job.SourceData
	if data == "" {
		data = job.Description
	}
	sum := sha256.Sum256([]byte(data))
	return JobSource{
		URL:       job.URL,
		Link:      job.Link,
		Source:    source,
		FetchedAt: fetchedAt.UTC(),
		Hash:      hex.EncodeToString(sum[:]),
		Data:      data,
	}
}

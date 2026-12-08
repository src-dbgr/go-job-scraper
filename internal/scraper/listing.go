package scraper

import (
	"context"
	"errors"
	"time"
)

// ListingState is what a portal says about a stored job when asked for its detail URL.
type ListingState int

const (
	// ListingListed: the portal still serves the job (200).
	ListingListed ListingState = iota + 1
	// ListingGone: the portal does not know the job any more (404).
	ListingGone
	// ListingExpired: the portal knows the job but its publication has ended (410).
	ListingExpired
)

// ListingCheck is the answer of a portal to one request for a job's detail URL.
type ListingCheck struct {
	State ListingState
	// EndDate is when the publication of an expired job ended by the portal's
	// publication end date (the end of that day in the portal's time zone, in UTC);
	// zero if it is missing or cannot be read.
	EndDate time.Time
}

// ErrRateLimited is returned by a ListingChecker when the portal answers 429: the
// caller should stop sending requests.
var ErrRateLimited = errors.New("portal rate limit reached (HTTP 429)")

// ErrNotPortalURL is returned by a ListingChecker for a URL that is not a detail URL
// of its portal; no request is sent.
var ErrNotPortalURL = errors.New("not a detail URL of this portal")

// ListingChecker asks a portal once whether a stored job is still listed.
type ListingChecker interface {
	CheckListing(ctx context.Context, detailURL string) (ListingCheck, error)
}

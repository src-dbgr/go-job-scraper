package mongodb

import (
	"context"
	"errors"
	"time"

	"job-scraper/internal/apperrors"

	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Records of reported alerts (see storage.AlertStore): one document {profile, channel,
// url, sentAt} per job, profile and channel. A TTL index removes them after
// alertsSentTTL; a job is long delisted by then, so it cannot come back as new.
const (
	alertsSentCollection = "alerts_sent"
	alertsSentTTL        = 90 * 24 * time.Hour
	// oldAlertsSentIndex is the unique index of the first version, without channel.
	oldAlertsSentIndex = "uniq_profile_url"
)

// alertsSentIndexes are created at startup.
func alertsSentIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "profile", Value: 1}, {Key: "channel", Value: 1}, {Key: "url", Value: 1}},
			Options: options.Index().SetUnique(true).SetName("uniq_profile_channel_url"),
		},
		{
			Keys: bson.D{{Key: "sentAt", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(int32(alertsSentTTL / time.Second)).
				SetName("sent_at_ttl"),
		},
	}
}

// dropOldAlertsSentIndex removes the unique index without channel, which would reject
// the records of a second channel. Missing index or collection is fine.
func (c *Client) dropOldAlertsSentIndex(ctx context.Context) {
	if _, err := c.alertsSent().Indexes().DropOne(ctx, oldAlertsSentIndex); err == nil {
		log.Info().Str("collection", alertsSentCollection).Str("index", oldAlertsSentIndex).Msg("Dropped old index")
	}
}

func (c *Client) alertsSent() *mongo.Collection { return c.db.Collection(alertsSentCollection) }

// ClaimAlerts inserts one record per URL, unordered: a URL recorded before (unique
// index; another run or instance) is skipped, the others are inserted.
func (c *Client) ClaimAlerts(ctx context.Context, profile, channel string, urls []string, at time.Time) ([]string, error) {
	if len(urls) == 0 {
		return nil, nil
	}
	docs := make([]any, len(urls))
	for i, u := range urls {
		docs[i] = bson.D{
			{Key: "profile", Value: profile},
			{Key: "channel", Value: channel},
			{Key: "url", Value: u},
			{Key: "sentAt", Value: at.UTC()},
		}
	}
	_, err := c.alertsSent().InsertMany(ctx, docs, options.InsertMany().SetOrdered(false))
	if err == nil {
		return append([]string(nil), urls...), nil
	}
	var bwe mongo.BulkWriteException
	if !errors.As(err, &bwe) || bwe.WriteConcernError != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to record alerts", err)
	}
	failed := make(map[int]bool, len(bwe.WriteErrors))
	var other error
	for _, we := range bwe.WriteErrors {
		failed[we.Index] = true
		if !isDuplicateKeyCode(we.Code) && other == nil {
			other = apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to record alerts", errors.New(we.Message))
		}
	}
	var claimed []string
	for i, u := range urls {
		if !failed[i] {
			claimed = append(claimed, u)
		}
	}
	return claimed, other
}

// isDuplicateKeyCode reports whether a write error code is a unique index violation.
func isDuplicateKeyCode(code int) bool {
	return code == 11000 || code == 11001 || code == 12582
}

// ReleaseAlerts deletes the records of profile and channel for urls.
func (c *Client) ReleaseAlerts(ctx context.Context, profile, channel string, urls []string) error {
	if len(urls) == 0 {
		return nil
	}
	_, err := c.alertsSent().DeleteMany(ctx, bson.D{
		{Key: "profile", Value: profile},
		{Key: "channel", Value: channel},
		{Key: "url", Value: bson.D{{Key: "$in", Value: urls}}},
	})
	if err != nil {
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to release alerts", err)
	}
	return nil
}

package mongodb

import (
	"context"
	"time"

	"job-scraper/internal/apperrors"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Records of reported alerts (see storage.AlertStore): one document {profile, url,
// sentAt} per job and profile. A TTL index removes them after alertsSentTTL; a job is
// long delisted by then, so it cannot come back as new.
const (
	alertsSentCollection = "alerts_sent"
	alertsSentTTL        = 90 * 24 * time.Hour
)

// alertsSentIndexes are created at startup.
func alertsSentIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "profile", Value: 1}, {Key: "url", Value: 1}},
			Options: options.Index().SetUnique(true).SetName("uniq_profile_url"),
		},
		{
			Keys: bson.D{{Key: "sentAt", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(int32(alertsSentTTL / time.Second)).
				SetName("sent_at_ttl"),
		},
	}
}

func (c *Client) alertsSent() *mongo.Collection { return c.db.Collection(alertsSentCollection) }

// ClaimAlert inserts the record of profile and url; the unique index turns a second
// claim (another run, another instance) into false.
func (c *Client) ClaimAlert(ctx context.Context, profile, url string, at time.Time) (bool, error) {
	_, err := c.alertsSent().InsertOne(ctx, bson.D{
		{Key: "profile", Value: profile},
		{Key: "url", Value: url},
		{Key: "sentAt", Value: at.UTC()},
	})
	if mongo.IsDuplicateKeyError(err) {
		return false, nil
	}
	if err != nil {
		return false, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to record alert", err)
	}
	return true, nil
}

// ReleaseAlert deletes the record of profile and url.
func (c *Client) ReleaseAlert(ctx context.Context, profile, url string) error {
	_, err := c.alertsSent().DeleteOne(ctx, bson.D{{Key: "profile", Value: profile}, {Key: "url", Value: url}})
	if err != nil {
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to release alert", err)
	}
	return nil
}

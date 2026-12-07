package mongodb

import (
	"context"
	"errors"
	"time"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// The maintenance lock is one document in the locks collection. A TTL index on
// expiresAt removes an expired lock (MongoDB checks about once a minute); until then
// the expiresAt conditions below treat it as free.
const (
	locksCollection    = "locks"
	maintenanceLockID  = "maintenance"
	lockExpiresAtIndex = "expires_at_ttl"
)

// lockIndexes are created at startup.
func lockIndexes() []mongo.IndexModel {
	return []mongo.IndexModel{{
		Keys:    bson.D{{Key: "expiresAt", Value: 1}},
		Options: options.Index().SetExpireAfterSeconds(0).SetName(lockExpiresAtIndex),
	}}
}

func (c *Client) locks() *mongo.Collection { return c.db.Collection(locksCollection) }

// AcquireMaintenanceLock takes the lock if it is free or expired (see
// storage.MaintenanceLocker).
func (c *Client) AcquireMaintenanceLock(ctx context.Context, owner string, ttl time.Duration) (bool, *storage.MaintenanceLock, error) {
	now := time.Now().UTC()
	lock := storage.MaintenanceLock{Owner: owner, AcquiredAt: now, ExpiresAt: now.Add(ttl)}

	// Take over an expired lock the TTL monitor has not removed yet. Atomic: a second
	// taker no longer matches the new expiresAt.
	res, err := c.locks().UpdateOne(ctx,
		bson.D{{Key: "_id", Value: maintenanceLockID}, {Key: "expiresAt", Value: bson.D{{Key: "$lte", Value: now}}}},
		bson.D{{Key: "$set", Value: lock}})
	if err != nil {
		return false, nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to take over maintenance lock", err)
	}
	if res.MatchedCount > 0 {
		return true, nil, nil
	}

	_, err = c.locks().InsertOne(ctx, bson.D{
		{Key: "_id", Value: maintenanceLockID},
		{Key: "owner", Value: lock.Owner},
		{Key: "acquiredAt", Value: lock.AcquiredAt},
		{Key: "expiresAt", Value: lock.ExpiresAt},
	})
	if err == nil {
		return true, nil, nil
	}
	if !mongo.IsDuplicateKeyError(err) {
		return false, nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to take maintenance lock", err)
	}
	holder, err := c.MaintenanceLockHolder(ctx)
	if err != nil {
		return false, nil, err
	}
	if holder == nil {
		// Expired or released between the two steps: the caller may simply retry.
		holder = &storage.MaintenanceLock{}
	}
	return false, holder, nil
}

// RenewMaintenanceLock extends the lock of owner (see storage.MaintenanceLocker).
func (c *Client) RenewMaintenanceLock(ctx context.Context, owner string, ttl time.Duration) (bool, error) {
	res, err := c.locks().UpdateOne(ctx,
		bson.D{{Key: "_id", Value: maintenanceLockID}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "expiresAt", Value: time.Now().UTC().Add(ttl)}}}})
	if err != nil {
		return false, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to renew maintenance lock", err)
	}
	return res.MatchedCount > 0, nil
}

// ReleaseMaintenanceLock removes the lock of owner (see storage.MaintenanceLocker).
func (c *Client) ReleaseMaintenanceLock(ctx context.Context, owner string) error {
	_, err := c.locks().DeleteOne(ctx, bson.D{{Key: "_id", Value: maintenanceLockID}, {Key: "owner", Value: owner}})
	if err != nil {
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to release maintenance lock", err)
	}
	return nil
}

// MaintenanceLockHolder returns the unexpired maintenance lock, or nil.
func (c *Client) MaintenanceLockHolder(ctx context.Context) (*storage.MaintenanceLock, error) {
	var lock storage.MaintenanceLock
	err := c.locks().FindOne(ctx, bson.D{
		{Key: "_id", Value: maintenanceLockID},
		{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: time.Now().UTC()}}},
	}).Decode(&lock)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to read maintenance lock", err)
	}
	return &lock, nil
}

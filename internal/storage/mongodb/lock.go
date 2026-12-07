package mongodb

import (
	"context"
	"regexp"
	"strings"
	"time"

	"job-scraper/internal/apperrors"
	"job-scraper/internal/storage"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Locks are documents in the locks collection (see storage.Lock). A TTL index on
// expiresAt removes expired locks (MongoDB checks about once a minute); until then the
// expiresAt conditions below treat them as free.
const (
	locksCollection    = "locks"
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

// AcquireLock takes lock id if it is free or expired (see storage.Locker).
func (c *Client) AcquireLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, *storage.Lock, error) {
	// A lock released or expired between the insert and the read: one more attempt.
	for attempt := 1; ; attempt++ {
		acquired, holder, err := c.tryAcquireLock(ctx, id, owner, ttl)
		if err != nil || acquired || holder != nil || attempt == 2 {
			if !acquired && holder == nil && err == nil {
				holder = &storage.Lock{ID: id} // gone again: report it as held, unknown owner
			}
			return acquired, holder, err
		}
	}
}

// tryAcquireLock makes one attempt; acquired false with holder nil means the lock was
// held at the insert but gone at the read.
func (c *Client) tryAcquireLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, *storage.Lock, error) {
	now := time.Now().UTC()
	lock := storage.Lock{ID: id, Owner: owner, AcquiredAt: now, ExpiresAt: now.Add(ttl)}

	// Take over an expired lock the TTL monitor has not removed yet. Atomic: a second
	// taker no longer matches the new expiresAt.
	res, err := c.locks().ReplaceOne(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "expiresAt", Value: bson.D{{Key: "$lte", Value: now}}}}, lock)
	if err != nil {
		return false, nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to take over lock", err)
	}
	if res.MatchedCount > 0 {
		return true, nil, nil
	}
	if _, err = c.locks().InsertOne(ctx, lock); err == nil {
		return true, nil, nil
	} else if !mongo.IsDuplicateKeyError(err) {
		return false, nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to take lock", err)
	}
	held, err := c.ActiveLocks(ctx, id)
	if err != nil || len(held) == 0 {
		return false, nil, err
	}
	return false, &held[0], nil
}

// RenewLock extends lock id of owner (see storage.Locker).
func (c *Client) RenewLock(ctx context.Context, id, owner string, ttl time.Duration) (bool, error) {
	res, err := c.locks().UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "owner", Value: owner}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "expiresAt", Value: time.Now().UTC().Add(ttl)}}}})
	if err != nil {
		return false, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to renew lock", err)
	}
	return res.MatchedCount > 0, nil
}

// ReleaseLock removes lock id of owner (see storage.Locker).
func (c *Client) ReleaseLock(ctx context.Context, id, owner string) error {
	_, err := c.locks().DeleteOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "owner", Value: owner}})
	if err != nil {
		return apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to release lock", err)
	}
	return nil
}

// activeLocksFilter selects the unexpired locks with ID id, or with an ID starting with
// id if it ends with ":".
func activeLocksFilter(id string, now time.Time) bson.D {
	var idCond any = id
	if strings.HasSuffix(id, ":") {
		idCond = bson.D{{Key: "$regex", Value: "^" + regexp.QuoteMeta(id)}}
	}
	return bson.D{{Key: "_id", Value: idCond}, {Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}}}
}

// ActiveLocks returns the unexpired locks with ID id or prefix id (see storage.LockReader).
func (c *Client) ActiveLocks(ctx context.Context, id string) ([]storage.Lock, error) {
	cursor, err := c.locks().Find(ctx, activeLocksFilter(id, time.Now().UTC()),
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to read locks", err)
	}
	defer closeCursor(ctx, cursor)
	locks := []storage.Lock{}
	if err := cursor.All(ctx, &locks); err != nil {
		return nil, apperrors.NewBaseError(apperrors.ErrCodeStorage, "failed to decode locks", err)
	}
	return locks, nil
}

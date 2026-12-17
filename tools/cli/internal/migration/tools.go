package migration

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func flushBatch(ctx context.Context, collection *mongo.Collection, batch []interface{}) error {
	if len(batch) == 0 {
		return nil
	}
	opts := options.InsertMany().SetOrdered(false)
	_, err := collection.InsertMany(ctx, batch, opts)
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return fmt.Errorf("insert batch: %w", err)
	}
	return nil
}

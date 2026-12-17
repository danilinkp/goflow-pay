package migration

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func MigrateNotifications(ctx context.Context, postgresDSN, mongoDSN, mongoDBName string, batchSize int) error {
	pg, err := pgxpool.New(ctx, postgresDSN)
	if err != nil {
		return fmt.Errorf("postgres connect: %w", err)
	}
	defer pg.Close()

	mongoClient, err := mongo.Connect(options.Client().ApplyURI(mongoDSN))
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer func() { _ = mongoClient.Disconnect(ctx) }()

	db := mongoClient.Database(mongoDBName)

	fmt.Println("  notifications...")

	tx, err := pg.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	_, err = tx.Exec(ctx, "DECLARE cur CURSOR FOR SELECT notification_id, user_id, title, message, source_id, created_at, updated_at FROM notifications")
	if err != nil {
		return fmt.Errorf("declare cursor: %w", err)
	}

	collection := db.Collection("notifications")
	total := 0

	for {
		batch, err := fetchNotificationBatch(ctx, tx, batchSize)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		if err = flushBatch(ctx, collection, batch); err != nil {
			return err
		}
		total += len(batch)
		fmt.Printf("    inserted %d docs\n", total)
	}

	fmt.Printf("    total: %d\n", total)
	return nil
}

func fetchNotificationBatch(ctx context.Context, tx pgx.Tx, batchSize int) ([]interface{}, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf("FETCH %d FROM cur", batchSize))
	if err != nil {
		return nil, fmt.Errorf("fetch: %w", err)
	}
	defer rows.Close()

	var batch []interface{}
	for rows.Next() {
		var (
			notificationId uuid.UUID
			userId         uuid.UUID
			title          *string
			message        *string
			sourceId       uuid.UUID
			createdAt      time.Time
			updatedAt      time.Time
		)
		if err = rows.Scan(&notificationId, &userId, &title, &message, &sourceId, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		batch = append(batch, bson.M{
			"_id":        notificationId,
			"user_id":    userId,
			"title":      title,
			"message":    message,
			"source_id":  sourceId,
			"created_at": createdAt,
			"updated_at": updatedAt,
		})
	}
	return batch, rows.Err()
}

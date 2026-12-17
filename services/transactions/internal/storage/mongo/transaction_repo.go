package mongo

import (
	"context"
	"errors"
	"fmt"
	"time"
	"transactions/internal/domain"
	"transactions/internal/domain/entities"
	"transactions/internal/storage/mongo/models"

	"github.com/google/uuid"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type TransactionRepo struct {
	collection *mongo.Collection
}

func NewTransactionRepo(db *mongo.Database) *TransactionRepo {
	return &TransactionRepo{
		collection: db.Collection("transactions"),
	}
}

func (r *TransactionRepo) EnsureIndexes(ctx context.Context) error {
	op := "TransactionRepo.EnsureIndexes"

	indexes := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "idempotency_key", Value: 1}},
			Options: options.Index().SetName("idx_idempotency_key").SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "from_account_id", Value: 1}, {Key: "created_at", Value: -1}},
			Options: options.Index().SetName("idx_from_account_id_created_at"),
		},
		{
			Keys:    bson.D{{Key: "to_account_id", Value: 1}, {Key: "created_at", Value: -1}},
			Options: options.Index().SetName("idx_to_account_id_created_at"),
		},
		{
			Keys:    bson.D{{Key: "status", Value: 1}, {Key: "updated_at", Value: 1}},
			Options: options.Index().SetName("idx_status_updated_at"),
		},
	}

	_, err := r.collection.Indexes().CreateMany(ctx, indexes)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}

	return nil
}

func (r *TransactionRepo) Save(ctx context.Context, transaction *entities.Transaction) error {
	op := "TransactionRepo.Save"

	txModel := models.ToTransactionModel(transaction)
	_, err := r.collection.InsertOne(ctx, txModel)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return fmt.Errorf("%s: %w", op, domain.ErrTransactionAlreadyExists)
		}
		return fmt.Errorf("%s: %w", op, err)
	}

	return nil
}

func (r *TransactionRepo) GetById(ctx context.Context, id uuid.UUID) (*entities.Transaction, error) {
	op := "TransactionRepo.GetById"

	var txModel models.TransactionModel
	filter := bson.M{"_id": id}
	err := r.collection.FindOne(ctx, filter).Decode(&txModel)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, fmt.Errorf("%s: %w", op, domain.ErrTransactionNotFound)
		}
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	return txModel.ToDomain(), nil
}

func (r *TransactionRepo) GetByIdempotencyKey(ctx context.Context, idempotencyKey string) (*entities.Transaction, error) {
	op := "TransactionRepo.GetByIdempotencyKey"

	var txModel models.TransactionModel
	filter := bson.M{"idempotency_key": idempotencyKey}
	err := r.collection.FindOne(ctx, filter).Decode(&txModel)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, fmt.Errorf("%s: %w", op, domain.ErrTransactionNotFound)
		}
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	return txModel.ToDomain(), nil
}

func (r *TransactionRepo) GetByAccountId(ctx context.Context, accountId uuid.UUID) ([]*entities.Transaction, error) {
	op := "TransactionRepo.GetByAccountId"

	filter := bson.M{
		"$or": bson.A{
			bson.M{"from_account_id": accountId},
			bson.M{"to_account_id": accountId},
		},
	}

	opts := options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}})

	cursor, err := r.collection.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	var txModels []models.TransactionModel
	if err = cursor.All(ctx, &txModels); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	res := make([]*entities.Transaction, len(txModels))
	for i, tx := range txModels {
		res[i] = tx.ToDomain()
	}

	return res, nil
}

func (r *TransactionRepo) GetStale(ctx context.Context, olderThan time.Duration, statuses []string) ([]*entities.Transaction, error) {
	op := "TransactionRepo.GetStale"

	threshold := time.Now().Add(-olderThan)

	filter := bson.M{
		"status":     bson.M{"$in": statuses},
		"updated_at": bson.M{"$lt": threshold},
	}

	cursor, err := r.collection.Find(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	var txModels []models.TransactionModel
	if err = cursor.All(ctx, &txModels); err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}

	res := make([]*entities.Transaction, len(txModels))
	for i, tx := range txModels {
		res[i] = tx.ToDomain()
	}

	return res, nil
}

func (r *TransactionRepo) UpdateStatus(ctx context.Context, txId uuid.UUID, status string) error {
	op := "TransactionRepo.UpdateStatus"

	filter := bson.M{"_id": txId}
	update := bson.M{"$set": bson.M{"status": status, "updated_at": time.Now().UTC()}}

	result, err := r.collection.UpdateOne(ctx, filter, update)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if result.MatchedCount == 0 {
		return fmt.Errorf("%s: %w", op, domain.ErrTransactionNotFound)
	}

	return nil
}

func (r *TransactionRepo) List(ctx context.Context, accountIds []uuid.UUID, status string, currency string, limit, offset int) ([]*entities.Transaction, int, error) {
	op := "TransactionRepo.List"

	filter := bson.M{}
	if len(accountIds) > 0 {
		filter["$or"] = []bson.M{
			{"from_account_id": bson.M{"$in": accountIds}},
			{"to_account_id": bson.M{"$in": accountIds}},
		}
	}
	if status != "" {
		filter["status"] = status
	}
	if currency != "" {
		filter["currency"] = currency
	}

	total, err := r.collection.CountDocuments(ctx, filter)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", op, err)
	}

	findOpts := options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}})
	if limit > 0 {
		findOpts.SetLimit(int64(limit))
	}
	if offset > 0 {
		findOpts.SetSkip(int64(offset))
	}

	cursor, err := r.collection.Find(ctx, filter, findOpts)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _ = cursor.Close(ctx) }()

	var txModels []models.TransactionModel
	if err = cursor.All(ctx, &txModels); err != nil {
		return nil, 0, fmt.Errorf("%s: %w", op, err)
	}

	res := make([]*entities.Transaction, len(txModels))
	for i, tx := range txModels {
		res[i] = tx.ToDomain()
	}

	return res, int(total), nil
}

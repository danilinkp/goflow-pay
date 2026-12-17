package notificationskafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"notifications/internal/service"
	"shared/pkg/outbox"
	"shared/pkg/tracing"
	"time"

	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

type NotificationConsumer struct {
	service *service.NotificationService
	reader  *kafka.Reader
	logger  *slog.Logger
}

func NewNotificationConsumer(brokers []string, topic string, service *service.NotificationService, logger *slog.Logger) *NotificationConsumer {
	c := kafka.ReaderConfig{
		Brokers:         brokers,
		Topic:           topic,
		MinBytes:        10e3,
		MaxBytes:        10e6,
		MaxWait:         1 * time.Second,
		ReadLagInterval: -1,
		GroupID:         "notification-consumer-group",
		StartOffset:     kafka.LastOffset,
	}
	return &NotificationConsumer{
		service: service,
		reader:  kafka.NewReader(c),
		logger:  logger,
	}
}

func (c *NotificationConsumer) Run(ctx context.Context) error {
	defer func() { _ = c.reader.Close() }()

	for {
		m, err := c.reader.FetchMessage(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return fmt.Errorf("fetch message: %w", err)
		}
		if err := c.processMessage(ctx, m); err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
	}
}

func (c *NotificationConsumer) processMessage(ctx context.Context, m kafka.Message) error {
	eventType := extractEventType(m.Headers)
	eventCtx, eventID := buildEventContext(ctx, m.Headers)
	eventCtx, span := otel.Tracer("goflow/kafka").Start(eventCtx, "consume "+string(eventType))
	defer span.End()

	if err := c.dispatchWithRetry(eventCtx, eventType, eventID, m.Value); err != nil {
		span.RecordError(err)
		return err
	}

	c.logger.Info("event processed", slog.String("event_id", eventID), slog.String("event_type", string(eventType)), slog.String("trace_id", tracing.TraceID(eventCtx)))
	if err := c.reader.CommitMessages(ctx, m); err != nil {
		return fmt.Errorf("commit message: %w", err)
	}
	return nil
}

func buildEventContext(ctx context.Context, headers []kafka.Header) (context.Context, string) {
	carrier := propagation.MapCarrier{}
	for _, header := range headers {
		carrier[header.Key] = string(header.Value)
	}
	eventCtx := otel.GetTextMapPropagator().Extract(ctx, carrier)
	eventID := carrier["event_id"]
	if id, err := uuid.Parse(eventID); err == nil {
		eventCtx = service.WithEventID(eventCtx, id)
	}
	return eventCtx, eventID
}

func (c *NotificationConsumer) dispatchWithRetry(ctx context.Context, eventType outbox.EventType, eventID string, payload []byte) error {
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		if err = c.dispatch(ctx, eventType, payload); err == nil {
			return nil
		}
		c.logger.Error("failed to dispatch event", slog.String("event_id", eventID), slog.String("event_type", string(eventType)), slog.String("trace_id", tracing.TraceID(ctx)), slog.Int("attempt", attempt), slog.String("error", err.Error()))
		if attempt < 3 {
			select {
			case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
			case <-ctx.Done():
				return context.Canceled
			}
		}
	}
	return fmt.Errorf("event processing failed after 3 attempts: %w", err)
}

func extractEventType(headers []kafka.Header) outbox.EventType {
	for _, h := range headers {
		if h.Key == "event_type" {
			return outbox.EventType(h.Value)
		}
	}
	return ""
}

func (c *NotificationConsumer) dispatch(ctx context.Context, eventType outbox.EventType, payload []byte) error {
	switch eventType {
	case outbox.EventTransferCompleted, outbox.EventTransferFailed:
		return c.dispatchTransfer(ctx, eventType, payload)
	case outbox.EventBankDepositCompleted, outbox.EventBankDepositFailed,
		outbox.EventBankWithdrawalCompleted, outbox.EventBankWithdrawalFailed:
		return c.dispatchBankOp(ctx, eventType, payload)
	case outbox.EventStatementGenerated:
		return c.dispatchStatement(ctx, payload)
	default:
		c.logger.Warn("unknown event type, skipping", slog.String("event_type", string(eventType)), slog.String("trace_id", tracing.TraceID(ctx)))
		return nil
	}
}

func (c *NotificationConsumer) dispatchTransfer(ctx context.Context, eventType outbox.EventType, payload []byte) error {
	var p TransferPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return fmt.Errorf("unmarshal TransferPayload: %w", err)
	}
	if eventType == outbox.EventTransferCompleted {
		return c.service.NotifyTransferCompleted(ctx, p.InitiatorID, p.TransactionID, p.Amount, p.Currency)
	}
	return c.service.NotifyTransferFailed(ctx, p.InitiatorID, p.TransactionID, p.Amount, p.Currency)
}

func (c *NotificationConsumer) dispatchBankOp(ctx context.Context, eventType outbox.EventType, payload []byte) error {
	var p BankOpPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return fmt.Errorf("unmarshal BankOpPayload: %w", err)
	}
	switch eventType {
	case outbox.EventBankDepositCompleted:
		return c.service.NotifyBankDepositCompleted(ctx, p.InitiatorID, p.AccountID, p.Amount, p.Currency)
	case outbox.EventBankDepositFailed:
		return c.service.NotifyBankDepositFailed(ctx, p.InitiatorID, p.AccountID, p.Amount, p.Currency)
	case outbox.EventBankWithdrawalCompleted:
		return c.service.NotifyBankWithdrawalCompleted(ctx, p.InitiatorID, p.AccountID, p.Amount, p.Currency)
	default:
		return c.service.NotifyBankWithdrawalFailed(ctx, p.InitiatorID, p.AccountID, p.Amount, p.Currency)
	}
}

func (c *NotificationConsumer) dispatchStatement(ctx context.Context, payload []byte) error {
	var p StatementPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return fmt.Errorf("unmarshal StatementPayload: %w", err)
	}
	var domainEntries []service.StatementEntry
	if len(p.Entries) > 0 {
		if err := json.Unmarshal(p.Entries, &domainEntries); err != nil {
			return fmt.Errorf("unmarshal StatementEntries: %w", err)
		}
	}
	return c.service.NotifyStatementGenerated(ctx, p.InitiatorID, p.AccountID, p.PeriodFrom, p.PeriodTo, p.OpeningBalance,
		p.ClosingBalance, p.TotalDebit, p.TotalCredit, p.Currency, domainEntries)
}

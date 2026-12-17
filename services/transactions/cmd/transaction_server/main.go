package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	mongoDB "shared/pkg/db/mongo"
	postgresPool "shared/pkg/db/postgres"
	"shared/pkg/logger"
	"shared/pkg/logger/sl"
	"shared/pkg/metrics"
	"shared/pkg/outbox"
	"shared/pkg/outbox/publisher/kafka"
	outboxMongoRepository "shared/pkg/outbox/repository/mongo"
	outboxRepository "shared/pkg/outbox/repository/postgres"
	"shared/pkg/tracing"
	trmmongo "shared/pkg/transactor/mongo"
	"sync"
	"syscall"
	"time"
	grpcapp "transactions/internal/app/grpc"
	grpcclient "transactions/internal/clients/grpc"
	"transactions/internal/config"
	"transactions/internal/infrastructure/workers"
	"transactions/internal/service"
	mongoRepo "transactions/internal/storage/mongo"
	"transactions/internal/storage/postgres"
	"transactions/migrations"

	trm "shared/pkg/transactor"

	trmpgx "github.com/avito-tech/go-transaction-manager/drivers/pgxv5/v2"
	"github.com/avito-tech/go-transaction-manager/trm/v2/manager"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
)

type txStorageDeps struct {
	transactionRepo service.TransactionRepository
	outboxRepo      outbox.OutboxRepository
	trmAdapter      trm.Transactioner
	cleanup         func()
}

func main() {
	cfg := config.MustLoad()
	shutdownTrace, err := tracing.Init(context.Background(), "transactions")
	if err != nil {
		panic(err)
	}
	defer func() { _ = shutdownTrace(context.Background()) }()

	start := time.Now()
	log := logger.New(cfg.Env, cfg.Log.Level, cfg.Log.Output, cfg.Log.File)
	log.Info("starting transaction service", "env", cfg.Env, "read_only", cfg.ReadOnly)

	ctx, stopApp := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopApp()

	deps := initTxStorage(ctx, cfg, log, start)
	defer deps.cleanup()

	accountClient, closeConn := initAccountGRPCClient(ctx, cfg, log, start)
	defer closeConn()

	transactionService := service.NewTransactionService(accountClient, deps.transactionRepo, deps.outboxRepo, deps.trmAdapter, log)

	var wg sync.WaitGroup
	closePub := startTxWorkers(ctx, cfg, deps.transactionRepo, deps.outboxRepo, transactionService, log, start, &wg)
	defer closePub()

	metrics.Serve(log, cfg.MetricsAddr)
	gRPCServer := grpcapp.NewTransactionApp(log, transactionService, cfg.GRPCServer.Port)

	errChan := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err = gRPCServer.Run(); err != nil {
			errChan <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("stopping application...")
	case err = <-errChan:
		log.Error("grpc server failed", sl.ErrWithStack(err), sl.Duration(time.Since(start)))
		stopApp()
	}

	gRPCServer.Stop()
	wg.Wait()
	log.Info("gracefully stopped")
}

func initTxStorage(ctx context.Context, cfg *config.Config, log *slog.Logger, start time.Time) txStorageDeps {
	if cfg.Storage.Type == "mongodb" {
		return initTxMongo(ctx, cfg, log)
	}
	return initTxPostgres(ctx, cfg, log, start)
}

func initTxMongo(ctx context.Context, cfg *config.Config, log *slog.Logger) txStorageDeps {
	mongoClient, err := mongoDB.NewClient(ctx, cfg.Storage.Mongo.URI, cfg.Storage.Mongo.ConnectTimeout)
	if err != nil {
		log.Error("failed to connect to mongodb", sl.Err(err))
		os.Exit(1)
	}
	db := mongoClient.Database(cfg.Storage.Mongo.Name)
	transactionRepo := mongoRepo.NewTransactionRepo(db)
	if err = transactionRepo.EnsureIndexes(ctx); err != nil {
		log.Error("failed to init mongodb repositories", sl.Err(err))
		os.Exit(1)
	}
	outboxRepo := outboxMongoRepository.NewOutboxRepo(db)
	if err = outboxRepo.EnsureIndexes(ctx); err != nil {
		log.Error("failed to init mongodb outbox", sl.Err(err))
		os.Exit(1)
	}
	return txStorageDeps{
		transactionRepo: transactionRepo,
		outboxRepo:      outboxRepo,
		trmAdapter:      trmmongo.NewMongoAdapter(mongoClient),
		cleanup:         func() { _ = mongoClient.Disconnect(ctx) },
	}
}

func initTxPostgres(ctx context.Context, cfg *config.Config, log *slog.Logger, start time.Time) txStorageDeps {
	pool, err := postgresPool.NewPool(ctx, cfg.Storage.Postgres.DSN(), cfg.Storage.Postgres.ConnectTimeout, cfg.Storage.Postgres.MaxRetriesTime)
	if err != nil {
		log.Error("failed to connect to db", sl.ErrWithStack(err), sl.Duration(time.Since(start)))
		os.Exit(1)
	}
	if cfg.ReadOnly {
		log.Info("read-only mode: migrations skipped")
	} else {
		if err = migrations.RunMigrations(pool); err != nil {
			log.Error("failed to run migrations", sl.ErrWithStack(err), sl.Duration(time.Since(start)))
			os.Exit(1)
		}
		log.Info("migrations applied")
	}
	trManager := manager.Must(trmpgx.NewDefaultFactory(pool))
	getter := trmpgx.DefaultCtxGetter
	return txStorageDeps{
		transactionRepo: postgres.NewTransactionRepo(pool, getter),
		outboxRepo:      outboxRepository.NewOutboxRepo(pool, getter),
		trmAdapter:      trm.NewAvitoAdapter(trManager),
		cleanup:         pool.Close,
	}
}

func initAccountGRPCClient(ctx context.Context, cfg *config.Config, log *slog.Logger, start time.Time) (*grpcclient.AccountGRPCClient, func()) {
	conn, err := grpc.NewClient(cfg.GRPCClient.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithChainUnaryInterceptor(tracing.UnaryClientInterceptor()))
	if err != nil {
		log.Error("failed to create account grpc client", sl.ErrWithStack(err), sl.Duration(time.Since(start)))
		os.Exit(1)
	}
	conn.Connect()
	readyCtx, readyCancel := context.WithTimeout(ctx, 10*time.Second)
	for state := conn.GetState(); state != connectivity.Ready; state = conn.GetState() {
		if !conn.WaitForStateChange(readyCtx, state) {
			log.Warn("account grpc client is not ready at startup", "state", conn.GetState())
			break
		}
	}
	readyCancel()
	return grpcclient.NewAccountGRPCClient(conn), func() { _ = conn.Close() }
}

func startTxWorkers(ctx context.Context, cfg *config.Config, transactionRepo service.TransactionRepository, outboxRepo outbox.OutboxRepository, transactionService *service.TransactionService, log *slog.Logger, start time.Time, wg *sync.WaitGroup) func() {
	if cfg.ReadOnly {
		log.Info("read-only mode: outbox and recover workers disabled")
		return func() {}
	}
	pub := kafka.NewPublisher(cfg.Kafka.Brokers())
	wg.Add(1)
	go func() {
		defer wg.Done()
		worker := outbox.NewWorker(log, outboxRepo, pub, cfg.Outbox.Interval, cfg.Outbox.BatchSize)
		worker.Run(ctx)
		log.Info("outbox worker stopped")
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		recoverWorker := workers.NewRecoverWorker(transactionRepo, transactionService, cfg.Recover.Interval, cfg.Recover.StaleAfter)
		recoverWorker.Run(ctx)
		log.Info("recover worker stopped")
	}()
	return func() {
		if closeErr := pub.Close(); closeErr != nil {
			log.Error("failed to close kafka publisher", sl.ErrWithStack(closeErr), sl.Duration(time.Since(start)))
		}
	}
}

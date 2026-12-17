package main

import (
	grpcapp "accounts/internal/app/grpc"
	"accounts/internal/config"
	"accounts/internal/infrastructure/bank"
	"accounts/internal/services"
	mongoRepo "accounts/internal/storage/mongo"
	"accounts/internal/storage/postgres"
	"accounts/migrations"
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
	outboxPgRepository "shared/pkg/outbox/repository/postgres"
	"shared/pkg/tracing"
	trmmongo "shared/pkg/transactor/mongo"
	"sync"
	"syscall"
	"time"

	trm "shared/pkg/transactor"

	trmpgx "github.com/avito-tech/go-transaction-manager/drivers/pgxv5/v2"
	"github.com/avito-tech/go-transaction-manager/trm/v2/manager"
)

type accountDeps struct {
	accountRepo          services.AccountRepository
	bankAccountRepo      services.BankAccountRepository
	accountOperationRepo services.AccountOperationRepository
	bankOperationRepo    services.BankOperationRepository
	statementRepo        services.StatementRepository
	outboxRepo           outbox.OutboxRepository
	trmAdapter           trm.Transactioner
	cleanup              func()
}

func main() {
	cfg := config.MustLoad()
	shutdownTrace, err := tracing.Init(context.Background(), "accounts")
	if err != nil {
		panic(err)
	}
	defer func() { _ = shutdownTrace(context.Background()) }()

	start := time.Now()
	log := logger.New(cfg.Env, cfg.Log.Level, cfg.Log.Output, cfg.Log.File)
	log.Info("starting account service", slog.String("env", cfg.Env), slog.Bool("read_only", cfg.ReadOnly))

	ctx, stopApp := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopApp()

	deps := initAccountDeps(ctx, cfg, log, start)
	defer deps.cleanup()

	bankGateway := bank.NewMockBankGateway(cfg.BankGateway.FailureRate)
	accountsService := services.NewAccountService(
		deps.accountRepo, deps.accountOperationRepo, deps.bankAccountRepo,
		deps.bankOperationRepo, deps.statementRepo, bankGateway, deps.outboxRepo, deps.trmAdapter, log,
	)

	var wg sync.WaitGroup
	closePub := startOutboxWorker(ctx, cfg, deps.outboxRepo, log, start, &wg)
	defer closePub()

	metrics.Serve(log, cfg.MetricsAddr)
	gRPCServer := grpcapp.NewAccountsApp(log, accountsService, cfg.GRPCServer.Port)

	errChan := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := gRPCServer.Run(); err != nil {
			errChan <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("stopping application...")
	case err := <-errChan:
		log.Error("grpc server failed", sl.ErrWithStack(err), sl.Duration(time.Since(start)))
		stopApp()
	}

	gRPCServer.Stop()
	wg.Wait()
	log.Info("gracefully stopped")
}

func initAccountDeps(ctx context.Context, cfg *config.Config, log *slog.Logger, start time.Time) accountDeps {
	if cfg.Storage.Type == "mongodb" {
		return initMongoDeps(ctx, cfg, log)
	}
	return initPostgresDeps(ctx, cfg, log, start)
}

func initMongoDeps(ctx context.Context, cfg *config.Config, log *slog.Logger) accountDeps {
	mongoClient, err := mongoDB.NewClient(ctx, cfg.Storage.Mongo.URI, cfg.Storage.Mongo.ConnectTimeout)
	if err != nil {
		log.Error("failed to connect to mongodb", sl.Err(err))
		os.Exit(1)
	}
	db := mongoClient.Database(cfg.Storage.Mongo.Name)
	repos := mongoRepo.NewRepositories(db)
	if err = repos.EnsureIndexes(ctx); err != nil {
		log.Error("failed to init mongodb repositories", sl.Err(err))
		os.Exit(1)
	}
	outboxRepo := outboxMongoRepository.NewOutboxRepo(db)
	if err = outboxRepo.EnsureIndexes(ctx); err != nil {
		log.Error("failed to init mongodb outbox", sl.Err(err))
		os.Exit(1)
	}
	return accountDeps{
		accountRepo:          repos.Account,
		bankAccountRepo:      repos.BankAccount,
		accountOperationRepo: repos.AccountOperation,
		bankOperationRepo:    repos.BankOperation,
		statementRepo:        repos.Statement,
		outboxRepo:           outboxRepo,
		trmAdapter:           trmmongo.NewMongoAdapter(mongoClient),
		cleanup:              func() { _ = mongoClient.Disconnect(ctx) },
	}
}

func initPostgresDeps(ctx context.Context, cfg *config.Config, log *slog.Logger, start time.Time) accountDeps {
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
	getter := trmpgx.DefaultCtxGetter
	trManager := manager.Must(trmpgx.NewDefaultFactory(pool))
	return accountDeps{
		accountRepo:          postgres.NewAccountRepo(pool, getter),
		bankAccountRepo:      postgres.NewBankAccountRepo(pool, getter),
		accountOperationRepo: postgres.NewAccountOperationRepo(pool, getter),
		bankOperationRepo:    postgres.NewBankOperationRepo(pool, getter),
		statementRepo:        postgres.NewStatementRepo(pool, getter),
		outboxRepo:           outboxPgRepository.NewOutboxRepo(pool, getter),
		trmAdapter:           trm.NewAvitoAdapter(trManager),
		cleanup:              pool.Close,
	}
}

func startOutboxWorker(ctx context.Context, cfg *config.Config, outboxRepo outbox.OutboxRepository, log *slog.Logger, start time.Time, wg *sync.WaitGroup) func() {
	if cfg.ReadOnly {
		log.Info("read-only mode: outbox worker disabled")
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
	return func() {
		if closeErr := pub.Close(); closeErr != nil {
			log.Error("failed to close kafka publisher", sl.ErrWithStack(closeErr), sl.Duration(time.Since(start)))
		}
	}
}

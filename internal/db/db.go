package db

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed all:migrations
var migrationsFS embed.FS

// Pinger abstracts DB reachability so callers can be tested with a stub.
type Pinger interface {
	Ping(ctx context.Context) error
}

func Connect(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return pgxpool.New(ctx, dsn)
}

// Migrate applies all pending migrations using goose.
func Migrate(ctx context.Context, dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	if err := db.PingContext(ctx); err != nil {
		return err
	}

	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return err
	}
	// Two serve replicas starting together with AUTO_MIGRATE would otherwise
	// apply the same migration concurrently; the session locker holds a
	// Postgres advisory lock for the duration of the run.
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, sub,
		goose.WithTableName("goose_db_version"),
		goose.WithSessionLocker(locker),
	)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}

// pgxPoolPinger wraps pgxpool.Pool to satisfy the Pinger interface.
type pgxPoolPinger struct{ pool *pgxpool.Pool }

func NewPinger(pool *pgxpool.Pool) Pinger { return &pgxPoolPinger{pool} }

func (p *pgxPoolPinger) Ping(ctx context.Context) error { return p.pool.Ping(ctx) }

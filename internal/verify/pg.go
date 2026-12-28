package verify

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type pgAdmin struct{ conn *pgx.Conn }

// Connect opens an admin connection with pgx, so no psql is needed.
func Connect(ctx context.Context, url string) (Admin, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if cfg.ConnectTimeout == 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &pgAdmin{conn: conn}, nil
}

func (a *pgAdmin) Role(ctx context.Context) (string, bool, error) {
	var name string
	var super bool
	err := a.conn.QueryRow(ctx, `SELECT current_user::text, rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&name, &super)
	return name, super, err
}

func (a *pgAdmin) Create(ctx context.Context, name string) error {
	_, err := a.conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	return err
}

func (a *pgAdmin) Drop(ctx context.Context, name string) error {
	_, err := a.conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	return err
}

func (a *pgAdmin) List(ctx context.Context) ([]DB, error) {
	rows, err := a.conn.Query(ctx, `
SELECT d.datname::text, pg_get_userbyid(d.datdba)::text,
       (SELECT count(*) FROM pg_stat_activity s WHERE s.datid = d.oid AND s.pid <> pg_backend_pid())::int
FROM pg_database d
WHERE NOT d.datistemplate`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DB, error) {
		var db DB
		err := r.Scan(&db.Name, &db.Owner, &db.Sessions)
		return db, err
	})
}

func (a *pgAdmin) Close() { _ = a.conn.Close(context.Background()) }

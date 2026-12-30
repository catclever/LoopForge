package main

import (
	"agentflow/internal/storagecompact"
	"context"
	"database/sql"
	"flag"
	"fmt"
	_ "github.com/go-sql-driver/mysql"
	"io"
	"os"
	"strings"
	"time"
)

func runCompact(args []string, out io.Writer) error {
	f := flag.NewFlagSet("compact", flag.ContinueOnError)
	apply := f.Bool("apply", false, "execute OPTIMIZE TABLE")
	backup := f.String("backup-id", "", "verified backup identifier")
	dsn := f.String("mysql-dsn", os.Getenv("AGENTFLOW_MYSQL_DSN"), "MySQL DSN")
	dbname := f.String("database", "", "expected database identity")
	datadir := f.String("data-dir", ".", "database filesystem path for free-space check")
	timeout := f.Duration("timeout", 30*time.Minute, "maximum command duration")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *timeout <= 0 {
		return fmt.Errorf("invalid arguments")
	}
	if strings.TrimSpace(*dsn) == "" {
		return fmt.Errorf("AGENTFLOW_MYSQL_DSN is required")
	}
	db, err := sql.Open("mysql", *dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	o := storagecompact.Options{Apply: *apply, BackupID: *backup, ExpectedDatabase: *dbname, DataDir: *datadir, AllowEnv: storagecompact.EnvEnabled(), MinFreeBytes: 1 << 30}
	return storagecompact.Run(ctx, db, o, func(r storagecompact.TableReport) error {
		_, err := fmt.Fprintf(out, "%s rows=%d data=%d index=%d elapsed=%s\n", r.Table, r.Rows, r.DataLength, r.IndexLength, r.Duration)
		return err
	})
}

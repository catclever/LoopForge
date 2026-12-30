package main

import (
	"agentflow/internal/storagecompact"
	"context"
	"database/sql"
	"flag"
	"fmt"
	_ "github.com/go-sql-driver/mysql"
	"log"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] != "compact" {
		fmt.Fprintln(os.Stderr, "usage: agentflow-storage compact [--apply --backup-id ID]")
		os.Exit(2)
	}
	f := flag.NewFlagSet("compact", flag.ExitOnError)
	apply := f.Bool("apply", false, "execute OPTIMIZE TABLE")
	backup := f.String("backup-id", "", "verified backup identifier")
	dsn := f.String("mysql-dsn", os.Getenv("AGENTFLOW_MYSQL_DSN"), "MySQL DSN")
	dbname := f.String("database", "", "expected database identity")
	datadir := f.String("data-dir", ".", "filesystem path for free-space check")
	_ = f.Parse(os.Args[2:])
	if strings.TrimSpace(*dsn) == "" {
		log.Fatal("AGENTFLOW_MYSQL_DSN is required")
	}
	db, err := sql.Open("mysql", *dsn)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	o := storagecompact.Options{Apply: *apply, BackupID: *backup, ExpectedDatabase: *dbname, DataDir: *datadir, AllowEnv: storagecompact.EnvEnabled(), MinFreeBytes: 1 << 30}
	err = storagecompact.Run(context.Background(), db, o, func(r storagecompact.TableReport) error {
		fmt.Printf("%s rows=%d data=%d index=%d elapsed=%s\n", r.Table, r.Rows, r.DataLength, r.IndexLength, r.Duration)
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
}

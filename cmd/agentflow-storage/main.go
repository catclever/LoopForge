// agentflow-storage is explicit administration only. It never starts services,
// runs schema DDL, or migrates/purges anything on platform startup.
package main

import (
	"agentflow/internal/repo"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: agentflow-storage inventory|migrate|verify|legacy-purge|reclaim|compact [flags]")
	}
	action := args[0]
	if action == "compact" {
		return runCompact(args[1:], out)
	}
	flags := flag.NewFlagSet("agentflow-storage", flag.ContinueOnError)
	planPath := flags.String("plan", "", "reviewed inventory plan JSON")
	dryRun := flags.Bool("dry-run", false, "generate a reclaim plan or preview without mutation")
	output := flags.String("output", "", "inventory output JSON (exclusive creation)")
	runID := flags.String("run", "", "filter inventory to a run")
	apply := flags.Bool("apply", false, "explicitly execute the reviewed plan")
	batch := flags.Int("batch-size", 5, "entries per invocation (1..100)")
	skip := flags.Int("skip", 0, "resume at this plan entry index")
	limit := flags.Int("limit", 1000, "maximum inventory entries")
	rate := flags.Int64("rate-bytes", 10<<20, "copy/read rate in bytes/sec; 0 disables throttling")
	observation := flags.Duration("observation", 14*24*time.Hour, "SQL retention after successful copy (minimum 1h)")
	backup := flags.String("backup-id", "", "verified paired DB/store backup identifier for purge")
	timeout := flags.Duration("timeout", 30*time.Minute, "maximum command duration")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *dryRun && *apply {
		return fmt.Errorf("--dry-run and --apply are mutually exclusive")
	}
	if flags.NArg() != 0 || *rate < 0 || *skip < 0 || *timeout <= 0 {
		return fmt.Errorf("invalid arguments")
	}
	if action != "inventory" && action != "migrate" && action != "verify" && action != "legacy-purge" && action != "reclaim" {
		return fmt.Errorf("unknown action %q", action)
	}
	if action != "inventory" && action != "reclaim" && *planPath == "" {
		return fmt.Errorf("--plan is required")
	}
	if action == "inventory" && *apply {
		return fmt.Errorf("inventory does not accept --apply")
	}
	store, err := repo.OpenStorageMaintenance("")
	if err != nil {
		return err
	}
	defer store.Close()
	root := os.Getenv("AGENTFLOW_STORAGE_ROOT")
	if root == "" {
		root = os.Getenv("AGENTFLOW_WORKSPACE_CHECKPOINT_DIR")
	}
	if err := store.ConfigureWorkspaceCheckpointDirectory(root, os.Getenv("AGENTFLOW_WORKSPACE_ROOT")); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if action == "inventory" || action == "reclaim" && !*apply && *planPath == "" {
		if *apply {
			return fmt.Errorf("inventory does not accept --apply")
		}
		plan, err := store.StorageInventory(ctx, *runID, *limit)
		if action == "reclaim" {
			plan.Operation = "reclaim"
		}
		if err != nil {
			return err
		}
		if *output != "" {
			file, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			defer file.Close()
			encoder = json.NewEncoder(file)
			encoder.SetIndent("", "  ")
		}
		return encoder.Encode(plan)
	}
	if *planPath == "" {
		return fmt.Errorf("--plan is required; create and review inventory first")
	}
	file, err := os.Open(*planPath)
	if err != nil {
		return err
	}
	defer file.Close()
	var plan repo.StoragePlan
	decoder := json.NewDecoder(io.LimitReader(file, 8<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return err
	}
	if *skip > len(plan.Entries) {
		return fmt.Errorf("skip exceeds plan length")
	}
	plan.Entries = plan.Entries[*skip:]
	opt := repo.StorageOptions{Apply: *apply, Batch: *batch, RateBytes: *rate, Observation: *observation, BackupID: *backup, PurgeEnabled: os.Getenv("AGENTFLOW_STORAGE_LEGACY_PURGE") == "true"}
	var results []repo.StorageResult
	switch action {
	case "reclaim":
		results, err = store.StorageReclaim(ctx, plan, opt)
	case "migrate":
		results, err = store.StorageMigrate(ctx, plan, opt)
	case "verify":
		results, err = store.StorageVerify(ctx, plan, opt)
	case "legacy-purge":
		results, err = store.StorageLegacyPurge(ctx, plan, opt)
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	if encodeErr := encoder.Encode(results); encodeErr != nil {
		return encodeErr
	}
	return err
}

//go:build !unix

package checkpointpolicy

import (
	"fmt"
	"os"
)

func Available(string) (int64, error) {
	return 0, fmt.Errorf("checkpoint disk budgets require a supported Unix filesystem")
}
func lockBudget(*os.File) error { return fmt.Errorf("checkpoint reservation locking unsupported") }
func unlockBudget(*os.File)     {}

func budgetBusy(error) bool { return false }

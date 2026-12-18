package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/domain"
)

// Preserve the stable code whether a conflict is caught by the CLI's
// preflight or by the server under the publication lock.
type commandError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"error"`
	Status  int    `json:"status,omitempty"`
}

func (e *commandError) Error() string {
	if e.Status == 0 {
		return e.Message
	}
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

// ReportError keeps diagnostic output separate from the command's stdout.
// Policy verdicts already have a report, even when they fail the build.
func ReportError(cmd *cobra.Command, err error) {
	if err == nil || errors.Is(err, ErrBreaking) || errors.Is(err, ErrMissingBaseline) || errors.Is(err, ErrReviewRequired) {
		return
	}
	w := cmd.ErrOrStderr()
	if format, _ := cmd.Flags().GetString("format"); format != "json" && format != "brief" {
		fmt.Fprintln(w, err)
		return
	}
	report := commandError{Message: err.Error()}
	var problem *commandError
	var app *domain.AppError
	switch {
	case errors.As(err, &problem):
		report.Code, report.Status = problem.Code, problem.Status
		if err == problem {
			report.Message = problem.Message
		}
	case errors.As(err, &app):
		report.Code = app.Code
	}
	_ = writeJSON(w, report)
}

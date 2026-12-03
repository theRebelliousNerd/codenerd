package regression

import "fmt"

// ValidateRunRecord checks that a persisted verdict is backed by consistent
// task results. A zero-task summary can be returned by the runner, but it
// doesn't substantiate a historical pass.
func (s Summary) ValidateRunRecord() error {
	if len(s.Results) == 0 {
		return fmt.Errorf("no task results")
	}
	if s.Total != len(s.Results) {
		return fmt.Errorf("total is %d for %d task results", s.Total, len(s.Results))
	}
	if s.DurationMs < 0 {
		return fmt.Errorf("negative run duration")
	}
	passed, failed, skipped := 0, 0, 0
	for i, result := range s.Results {
		if result.TaskID == "" || result.DurationMs < 0 {
			return fmt.Errorf("invalid task result at row %d", i+1)
		}
		if result.Success && (result.Skipped || result.TimedOut || result.ExitCode < 0 || result.Error != "") ||
			result.Skipped && result.TimedOut {
			return fmt.Errorf("contradictory task outcome at row %d", i+1)
		}
		switch {
		case result.Skipped:
			skipped++
		case result.Success:
			passed++
		default:
			failed++
		}
	}
	if s.Passed != passed || s.Failed != failed || s.Skipped != skipped {
		return fmt.Errorf("summary counters disagree with task results")
	}
	return nil
}

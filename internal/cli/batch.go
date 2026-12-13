package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/state"
)

type BatchTaskSpec struct {
	Project        string `json:"project"`
	Task           string `json:"task"`
	Prompt         string `json:"prompt"`
	Agent          string `json:"agent,omitempty"`
	Model          string `json:"model,omitempty"`
	Engine         string `json:"engine,omitempty"`
	Worktree       string `json:"worktree,omitempty"`
	AllowDirtyMain bool   `json:"allow_dirty_main,omitempty"`
	Base           string `json:"base,omitempty"`
	Branch         string `json:"branch,omitempty"`
}

type BatchTaskResult struct {
	Status       string `json:"status"`
	Project      string `json:"project,omitempty"`
	Task         string `json:"task,omitempty"`
	Model        string `json:"model,omitempty"`
	WindowID     string `json:"window_id,omitempty"`
	AgentBlockID string `json:"agent_block_id,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
	Branch       string `json:"branch,omitempty"`
	PickedUp     bool   `json:"picked_up,omitempty"`
	PickupReason string `json:"pickup_reason,omitempty"`
	Error        string `json:"error,omitempty"`
}

func newBatchCmd() *cobra.Command {
	var (
		rawJSON  string
		filePath string
	)

	cmd := &cobra.Command{
		Use:   "batch",
		Short: "Batch dispatcher: Dispatches tasks to multiple projects concurrently or sequentially",
		RunE: func(cmd *cobra.Command, args []string) error {
			var rawBytes []byte
			if rawJSON != "" {
				rawBytes = []byte(rawJSON)
			} else if filePath != "" {
				data, err := os.ReadFile(filePath)
				if err != nil {
					return fmt.Errorf("failed to read batch file: %w", err)
				}
				rawBytes = data
			} else {
				return fmt.Errorf("provide --json (-j) or --file (-f) with array of task specs")
			}

			var specs []BatchTaskSpec
			if err := json.Unmarshal(rawBytes, &specs); err != nil {
				return fmt.Errorf("invalid batch JSON: %w (must be array of task objects)", err)
			}

			stateByEngine := make(map[string]*state.State)
			var results []BatchTaskResult
			successCount := 0
			failCount := 0

			for _, spec := range specs {
				if spec.Project == "" {
					results = append(results, BatchTaskResult{
						Status: "error",
						Error:  "missing required 'project' in spec",
					})
					failCount++
					continue
				}

				out, err := executeTaskDispatch(cmd.Context(), dispatchFlowInput{
					ProjectQuery:   spec.Project,
					TaskSlug:       spec.Task,
					Prompt:         spec.Prompt,
					AgentFlag:      spec.Agent,
					ModelFlag:      spec.Model,
					EngineFlag:     spec.Engine,
					WorktreeFlag:   spec.Worktree,
					AllowDirtyMain: spec.AllowDirtyMain,
					BaseRef:        spec.Base,
					Branch:         spec.Branch,
					SkipCollisions: true,
					StatusLabel:    "dispatched",
					ErrOut:         cmd.ErrOrStderr(),
				})
				if err != nil {
					results = append(results, BatchTaskResult{
						Status:  "error",
						Project: spec.Project,
						Task:    spec.Task,
						Error:   err.Error(),
					})
					failCount++
					continue
				}

				if out.UpdatedState != nil {
					stateByEngine[out.EngineName] = out.UpdatedState
				}

				results = append(results, BatchTaskResult{
					Status:       "dispatched",
					Project:      out.ProjectName,
					Task:         out.TaskSlug,
					Model:        out.Model,
					WindowID:     out.WindowID,
					AgentBlockID: out.AgentBlockID,
					Cwd:          out.Cwd,
					WorktreePath: out.WorktreePath,
					Branch:       out.Branch,
					PickedUp:     out.PickedUp,
					PickupReason: out.PickupReason,
				})
				successCount++
			}

			var recWatch string
			for _, st := range stateByEngine {
				if rw := computeRecommendedWatch(st); rw != "" {
					recWatch = rw
					if strings.Contains(rw, "--all") {
						break
					}
				}
			}

			resp := map[string]any{
				"status":            "ok",
				"dispatched_count":  successCount,
				"failed_count":      failCount,
				"results":           results,
				"recommended_watch": recWatch,
			}

			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(resp)
		},
	}

	cmd.Flags().StringVarP(&rawJSON, "json", "j", "", "JSON array of task specs")
	cmd.Flags().StringVarP(&filePath, "file", "f", "", "Path to file containing JSON array of task specs")

	return cmd
}

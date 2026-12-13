package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/state"
)

func newDemoCmd() *cobra.Command {
	var (
		project    string
		task       string
		cmdStr     string
		focusOnly  bool
		engineName string
	)

	cmd := &cobra.Command{
		Use:   "demo",
		Short: "Focus task tab and optionally launch dev server split",
		RunE: func(cmd *cobra.Command, args []string) error {
			sessID, winID, blkID, projName, taskSlug, engName, err := resolveTargetWithEngine(project, task, "", "", "", engineName)
			if err != nil {
				return err
			}
			if sessID == "" || winID == "" {
				return fmt.Errorf("missing session_id or window_id for task '%s'", task)
			}

			var taskCwd string
			var taskPorts map[string]int
			if st, loadErr := state.LoadStateForEngine(engName); loadErr == nil {
				if p, pErr := st.FindProject(projName); pErr == nil {
					taskCwd = p.ProjectPath
					if taskSlug != "" {
						if t, tErr := p.FindTask(taskSlug); tErr == nil {
							if strings.TrimSpace(t.Cwd) != "" {
								taskCwd = t.Cwd
							} else if t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
								taskCwd = *t.WorktreePath
							}
							taskPorts = t.Ports
						}
					}
				}
			}

			eng, err := getEngine(engName)
			if err != nil {
				return err
			}
			if err := eng.Focus(cmd.Context(), sessID, winID); err != nil {
				return err
			}

			var devBlockID *string
			if cmdStr != "" && !focusOnly && blkID != "" {
				effectiveCmd := formatEnvPrefixedCmd(taskPorts, cmdStr)
				splitID, err := eng.OpenDevSplit(cmd.Context(), sessID, blkID, taskCwd, effectiveCmd)
				if err != nil {
					return fmt.Errorf("failed to open dev split: %w", err)
				}
				devBlockID = &splitID
			}

			resp := map[string]any{
				"status":    "ok",
				"project":   projName,
				"task":      taskSlug,
				"cwd":       taskCwd,
				"focused":   true,
				"dev_split": devBlockID,
			}
			if len(taskPorts) > 0 {
				resp["ports"] = taskPorts
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(resp)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project name")
	cmd.Flags().StringVarP(&task, "task", "t", "", "Task slug")
	cmd.Flags().StringVar(&cmdStr, "cmd", "", "Command to run in dev split pane (e.g. 'npm run dev')")
	cmd.Flags().BoolVar(&focusOnly, "focus-only", false, "Only switch focus without launching dev split")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")

	return cmd
}

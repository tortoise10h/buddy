package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newDispatchCmd() *cobra.Command {
	var (
		projectName    string
		taskSlug       string
		prompt         string
		agentName      string
		modelName      string
		engineName     string
		worktreeFlag   string
		noWorktree     bool
		allowDirtyMain bool
		baseRef        string
		branchName     string
		force          bool
		dryRun         bool
	)

	cmd := &cobra.Command{
		Use:   "dispatch",
		Short: "Fast-path atomic task dispatch",
		RunE: func(cmd *cobra.Command, args []string) error {
			if projectName == "" {
				return fmt.Errorf("missing required --project (-p) argument")
			}
			if prompt == "" {
				return fmt.Errorf("missing required --prompt (-m) argument")
			}

			out, err := executeTaskDispatch(cmd.Context(), dispatchFlowInput{
				ProjectQuery: projectName,
				TaskSlug:     taskSlug,
				Prompt:       prompt,
				AgentFlag:    agentName,
				ModelFlag:    modelName,
				EngineFlag:   engineName,
				WorktreeFlag:   worktreeFlag,
				NoWorktree:     noWorktree,
				AllowDirtyMain: allowDirtyMain,
				BaseRef:        baseRef,
				Branch:       branchName,
				Force:        force,
				DryRun:       dryRun,
				StatusLabel:  "dispatched",
				ErrOut:       cmd.ErrOrStderr(),
			})
			if err != nil {
				return err
			}
			return encodePrettyJSON(cmd.OutOrStdout(), out.Payload)
		},
	}

	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Project name or directory path")
	cmd.Flags().StringVarP(&prompt, "prompt", "m", "", "Task prompt to execute")
	cmd.Flags().StringVarP(&taskSlug, "task", "t", "", "Task slug (e.g. feat-auth)")
	cmd.Flags().StringVarP(&agentName, "agent", "a", "", "Agent CLI to launch (agy, pi, opencode, etc.)")
	cmd.Flags().StringVarP(&modelName, "model", "M", "", "Model override for the worker agent (e.g. gemini-4-neon-high or provider/model)")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")
	cmd.Flags().StringVar(&worktreeFlag, "worktree", "", "Worktree routing mode: auto, always, or never (bare --worktree equals always)")
	cmd.Flags().Lookup("worktree").NoOptDefVal = "always"
	cmd.Flags().BoolVar(&noWorktree, "no-worktree", false, "Shorthand for --worktree=never (run on main repo; still refuses if another active task occupies main)")
	cmd.Flags().BoolVar(&allowDirtyMain, "allow-dirty-main", false, "In auto mode, allow running on main repo despite uncommitted changes when no active task or in-progress git op blocks main")
	cmd.Flags().StringVar(&baseRef, "base", "", "Base branch, tag, or commit when creating a worktree")
	cmd.Flags().StringVar(&branchName, "branch", "", "Branch name for the new worktree (default: <branch_prefix><slug>)")
	cmd.Flags().BoolVar(&force, "force", false, "Bypass candidate duplicate guard and start a new task tab")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview routing and worktree plan without mutating disk or spawning a worker")

	return cmd
}

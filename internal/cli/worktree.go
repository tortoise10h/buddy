package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/project"
	"github.com/tortoise10h/buddy/internal/state"
	"github.com/tortoise10h/buddy/internal/worktree"
)

func newWorktreeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "worktree",
		Short: "Inspect, set up, remove, and prune Buddy-managed git worktrees",
		Run: func(cmd *cobra.Command, args []string) {
			_ = cmd.Help()
		},
	}

	cmd.AddCommand(newWorktreeCheckCmd())
	cmd.AddCommand(newWorktreeListCmd())
	cmd.AddCommand(newWorktreeSetupCmd())
	cmd.AddCommand(newWorktreeRemoveCmd())
	cmd.AddCommand(newWorktreePruneCmd())

	return cmd
}

func newWorktreeCheckCmd() *cobra.Command {
	var (
		projectName  string
		engineName   string
		maxDiffBytes int
		noSync       bool
	)

	cmd := &cobra.Command{
		Use:   "check",
		Short: "Inspect main repo occupancy, pending changes, and tracked diff summary for routing",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(projectName) == "" {
				return fmt.Errorf("missing required --project (-p) argument")
			}

			cfg, err := config.LoadConfig()
			if err != nil {
				return err
			}
			wtCfg := cfg.GetWorktreeConfig()

			engName := resolveActiveEngine(engineName)
			if !noSync {
				reconcileActiveIfStale(cmd.Context(), engName, defaultSyncTTL)
			}

			st, err := state.LoadStateForEngine(engName)
			if err != nil {
				return err
			}

			projName, projPath, err := project.ResolveProject(projectName, cfg, st)
			if err != nil {
				if p, findErr := st.FindProject(projectName); findErr == nil {
					projName = p.Name
					projPath = p.ProjectPath
				} else {
					return err
				}
			}

			decision, err := worktree.DecideRoute(cmd.Context(), worktree.RouteInput{
				Mode:         worktree.ModeAuto,
				State:        st,
				ProjectName:  projName,
				MainRepoPath: projPath,
				DirtyIgnore:  wtCfg.DirtyIgnore,
			})
			if err != nil {
				return err
			}

			if len(decision.DirtyFiles) > 0 || len(decision.IgnoredDirtyFiles) > 0 {
				summary := worktree.InspectDirtyDiff(cmd.Context(), projPath, maxDiffBytes)
				decision.DirtySummary = &summary
			}

			return encodePrettyJSON(cmd.OutOrStdout(), map[string]any{
				"project":              projName,
				"repo_path":            projPath,
				"engine":               engName,
				"can_allow_dirty_main": decision.Reason == "main_dirty",
				"routing":              decision,
			})
		},
	}

	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Project name or directory path")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")
	cmd.Flags().IntVar(&maxDiffBytes, "max-diff-bytes", 4096, "Maximum bytes of tracked git diff excerpt to include")
	cmd.Flags().BoolVar(&noSync, "no-sync", false, "Skip automatic live-pane reconciliation before checking occupancy")

	return cmd
}

type worktreeListItem struct {
	Project   string         `json:"project"`
	TaskSlug  string         `json:"task_slug,omitempty"`
	Engine    string         `json:"engine,omitempty"`
	Path      string         `json:"path"`
	Branch    string         `json:"branch,omitempty"`
	Owner     string         `json:"owner,omitempty"`
	Status    string         `json:"status,omitempty"`
	IsDirty   bool           `json:"is_dirty"`
	Ports     map[string]int `json:"ports,omitempty"`
	Untracked bool           `json:"untracked,omitempty"`
}

func newWorktreeListCmd() *cobra.Command {
	var (
		projectName string
		formatStr   string
		engineName  string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List tracked and git-registered worktrees",
		RunE: func(cmd *cobra.Command, args []string) error {
			engName := resolveActiveEngine(engineName)
			st, err := state.LoadStateForEngine(engName)
			if err != nil {
				return err
			}

			projects := st.Projects
			if projectName != "" {
				if p, findErr := st.FindProject(projectName); findErr == nil {
					projects = map[string]state.ProjectState{p.Name: *p}
				} else {
					cfg, _ := config.LoadConfig()
					pName, pPath, resErr := project.ResolveProject(projectName, cfg, st)
					if resErr != nil {
						return resErr
					}
					projects = map[string]state.ProjectState{
						pName: {Name: pName, ProjectPath: pPath, Tasks: map[string]state.TaskState{}},
					}
				}
			}

			projNames := make([]string, 0, len(projects))
			for pName := range projects {
				projNames = append(projNames, pName)
			}
			sort.Strings(projNames)

			var items []worktreeListItem
			for _, pName := range projNames {
				pData := projects[pName]
				seenPaths := make(map[string]bool)

				slugs := make([]string, 0, len(pData.Tasks))
				for slug := range pData.Tasks {
					slugs = append(slugs, slug)
				}
				sort.Strings(slugs)

				for _, slug := range slugs {
					t := pData.Tasks[slug]
					if t.WorktreePath == nil || strings.TrimSpace(*t.WorktreePath) == "" {
						continue
					}
					wtPath := strings.TrimSpace(*t.WorktreePath)
					seenPaths[worktree.CanonicalPath(wtPath)] = true
					branch := ""
					if t.Branch != nil {
						branch = *t.Branch
					}
					info := worktree.InspectMainRepo(cmd.Context(), wtPath)
					realDirty, _ := worktree.FilterInternalArtifacts(info.DirtyEntries)
					items = append(items, worktreeListItem{
						Project:  pName,
						TaskSlug: slug,
						Engine:   t.GetEngine(),
						Path:     wtPath,
						Branch:   branch,
						Owner:    t.WorktreeOwner,
						Status:   t.Status,
						IsDirty:  len(realDirty) > 0,
						Ports:    t.Ports,
					})
				}

				if pData.ProjectPath != "" {
					if gitEntries, gErr := worktree.ListGitWorktrees(cmd.Context(), pData.ProjectPath); gErr == nil {
						for _, ge := range gitEntries {
							if worktree.SamePath(ge.Path, pData.ProjectPath) {
								continue
							}
							if seenPaths[worktree.CanonicalPath(ge.Path)] {
								continue
							}
							info := worktree.InspectMainRepo(cmd.Context(), ge.Path)
							realDirty, _ := worktree.FilterInternalArtifacts(info.DirtyEntries)
							items = append(items, worktreeListItem{
								Project:   pName,
								Path:      ge.Path,
								Branch:    ge.Branch,
								Status:    "untracked",
								IsDirty:   len(realDirty) > 0,
								Untracked: true,
							})
						}
					}
				}
			}

			if items == nil {
				items = []worktreeListItem{}
			}

			if strings.ToLower(formatStr) == "table" {
				fmt.Fprintf(cmd.OutOrStdout(), "%-14s %-18s %-20s %-10s %-7s %s\n", "PROJECT", "TASK", "BRANCH", "STATUS", "DIRTY", "PATH")
				fmt.Fprintln(cmd.OutOrStdout(), strings.Repeat("-", 90))
				for _, it := range items {
					taskLabel := it.TaskSlug
					if taskLabel == "" {
						taskLabel = "(git)"
					}
					dirtyStr := "clean"
					if it.IsDirty {
						dirtyStr = "dirty"
					}
					fmt.Fprintf(cmd.OutOrStdout(), "%-14s %-18s %-20s %-10s %-7s %s\n", it.Project, taskLabel, it.Branch, it.Status, dirtyStr, it.Path)
				}
				return nil
			}

			return encodePrettyJSON(cmd.OutOrStdout(), map[string]any{
				"engine":    engName,
				"count":     len(items),
				"worktrees": items,
			})
		},
	}

	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Filter by project name")
	cmd.Flags().StringVarP(&formatStr, "format", "f", "json", "Output format: json, table")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")

	return cmd
}

func newWorktreeSetupCmd() *cobra.Command {
	var (
		projectName string
		taskSlug    string
		rerun       bool
		engineName  string
	)

	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Run or retry the layered setup engine on a task's worktree",
		RunE: func(cmd *cobra.Command, args []string) error {
			if projectName == "" || taskSlug == "" {
				return fmt.Errorf("both --project (-p) and --task (-t) are required")
			}
			cfg, _ := config.LoadConfig()
			wtCfg := cfg.GetWorktreeConfig()

			engName := resolveActiveEngine(engineName)
			st, err := state.LoadStateForEngine(engName)
			if err != nil {
				return err
			}
			proj, err := st.FindProject(projectName)
			if err != nil {
				return err
			}
			t, err := proj.FindTask(taskSlug)
			if err != nil {
				return err
			}
			if t.WorktreePath == nil || strings.TrimSpace(*t.WorktreePath) == "" {
				return fmt.Errorf("task '%s/%s' does not have a worktree path", proj.Name, t.TaskSlug)
			}

			res := worktree.RunSetup(cmd.Context(), worktree.SetupOptions{
				MainRepoPath:      proj.ProjectPath,
				WorktreePath:      *t.WorktreePath,
				TaskSlug:          t.TaskSlug,
				CopyEnv:           wtCfg.CopyEnv,
				IgnoreEnv:         wtCfg.IgnoreEnv,
				Ports:             t.Ports,
				EnableAPFSClone:   wtCfg.APFSClone == nil || *wtCfg.APFSClone,
				SkipDepInstall:    false,
				RunInstallCommand: true,
			})

			return encodePrettyJSON(cmd.OutOrStdout(), map[string]any{
				"project":       proj.Name,
				"task":          t.TaskSlug,
				"worktree_path": *t.WorktreePath,
				"rerun":         rerun,
				"setup":         res,
			})
		},
	}

	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Project name")
	cmd.Flags().StringVarP(&taskSlug, "task", "t", "", "Task slug")
	cmd.Flags().BoolVar(&rerun, "rerun", false, "Re-run setup steps on the existing worktree")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")

	return cmd
}

func newWorktreeRemoveCmd() *cobra.Command {
	var (
		projectName  string
		taskSlug     string
		deleteBranch bool
		force        bool
		dryRun       bool
		engineName   string
	)

	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Safely remove a task's git worktree (refuses dirty/unmerged without --force)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if projectName == "" || taskSlug == "" {
				return fmt.Errorf("both --project (-p) and --task (-t) are required")
			}

			engName := resolveActiveEngine(engineName)
			st, err := state.LoadStateForEngine(engName)
			if err != nil {
				return err
			}
			proj, err := st.FindProject(projectName)
			if err != nil {
				return err
			}
			t, err := proj.FindTask(taskSlug)
			if err != nil {
				return err
			}
			if t.WorktreePath == nil || strings.TrimSpace(*t.WorktreePath) == "" {
				return fmt.Errorf("task '%s/%s' does not have a worktree path", proj.Name, t.TaskSlug)
			}

			if force && !dryRun {
				fmt.Fprintf(cmd.ErrOrStderr(), "WARN: force-removing worktree %q for '%s/%s'\n", *t.WorktreePath, proj.Name, t.TaskSlug)
			}

			res, err := removeTaskWorktree(cmd.Context(), engName, *proj, *t, deleteBranch, force, dryRun)
			if err != nil {
				return err
			}

			if !dryRun && t.WorktreeOwner == "engine" && engName == "t3" {
				fmt.Fprintf(cmd.ErrOrStderr(), "[buddy] removed T3 worktree %q (T3 UI thread history remains intact)\n", *t.WorktreePath)
			}

			return encodePrettyJSON(cmd.OutOrStdout(), map[string]any{
				"status":         "ok",
				"dry_run":        dryRun,
				"project":        proj.Name,
				"task":           t.TaskSlug,
				"worktree_path":  *t.WorktreePath,
				"removed":        res.Removed,
				"branch_deleted": res.BranchDeleted,
				"pruned":         res.Pruned,
			})
		},
	}

	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Project name")
	cmd.Flags().StringVarP(&taskSlug, "task", "t", "", "Task slug")
	cmd.Flags().BoolVar(&deleteBranch, "delete-branch", false, "Also delete the local worktree branch (refuses unmerged without --force)")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force remove dirty worktree / force delete unmerged branch (requires explicit user consent)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview removal without modifying disk or git")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")

	return cmd
}

func newWorktreePruneCmd() *cobra.Command {
	var (
		projectName string
		dryRun      bool
		engineName  string
	)

	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Prune stale git worktree metadata and empty ~/.buddy/worktree/<project> directories",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, _ := config.LoadConfig()
			wtCfg := cfg.GetWorktreeConfig()
			wtRoot, err := worktree.ResolveWorktreeRoot(state.GetBuddyDir(), wtCfg.Root)
			if err != nil {
				return err
			}

			engName := resolveActiveEngine(engineName)
			st, err := state.LoadStateForEngine(engName)
			if err != nil {
				return err
			}

			projects := st.Projects
			if projectName != "" {
				p, findErr := st.FindProject(projectName)
				if findErr != nil {
					return findErr
				}
				projects = map[string]state.ProjectState{p.Name: *p}
			}

			var prunedProjects []string
			var removedDirs []string

			projNames := make([]string, 0, len(projects))
			for pName := range projects {
				projNames = append(projNames, pName)
			}
			sort.Strings(projNames)

			for _, pName := range projNames {
				pData := projects[pName]
				parentDir := ""
				if candidatePath, _, pErr := worktree.ResolveWorktreePath(state.GetBuddyDir(), wtCfg.Root, pName, "probe"); pErr == nil {
					candParent := filepath.Dir(candidatePath)
					if worktree.IsStrictSubdir(candParent, wtRoot) {
						if fi, sErr := os.Stat(candParent); sErr == nil && fi.IsDir() {
							parentDir = candParent
						}
					}
				}
				dirRemoved, pErr := worktree.Prune(cmd.Context(), pData.ProjectPath, parentDir, dryRun)
				if pErr != nil {
					continue
				}
				prunedProjects = append(prunedProjects, pName)
				if dirRemoved && parentDir != "" {
					removedDirs = append(removedDirs, parentDir)
				}
			}

			if prunedProjects == nil {
				prunedProjects = []string{}
			}
			if removedDirs == nil {
				removedDirs = []string{}
			}

			return encodePrettyJSON(cmd.OutOrStdout(), map[string]any{
				"status":             "ok",
				"dry_run":            dryRun,
				"pruned_projects":    prunedProjects,
				"removed_empty_dirs": removedDirs,
			})
		},
	}

	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Filter by project name")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview prune without modifying git or directories")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")

	return cmd
}

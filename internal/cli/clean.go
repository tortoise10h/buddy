package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/state"
	"github.com/tortoise10h/buddy/internal/worktree"
)

var errAlreadyCleaned = errors.New("task already cleaned")

func isCleanableStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == "closed" || s == "done"
}

func removeSeenEntry(engineName, key string) {
	seenPath := state.GetStateSeenPathForEngine(engineName)
	data, err := os.ReadFile(seenPath)
	if err != nil {
		return
	}
	seen := make(map[string]seenTaskInfo)
	if err := json.Unmarshal(data, &seen); err != nil {
		return
	}
	if _, exists := seen[key]; !exists {
		return
	}
	delete(seen, key)
	if updated, err := json.MarshalIndent(seen, "", "  "); err == nil {
		_ = os.WriteFile(seenPath, updated, 0644)
	}
}

func newTaskCleanCmd() *cobra.Command {
	var (
		projectName       string
		taskSlug          string
		reason            string
		force             bool
		closeFirst        bool
		allClosed         bool
		dryRun            bool
		pruneEmptyProject bool
		removeWorktree    bool
		keepWorktree      bool
		deleteBranch      bool
		engineName        string
	)

	cmd := &cobra.Command{
		Use:   "clean",
		Short: "Remove a closed task from Buddy's active engine state, remove its worktree by default, and append an audit record to task history.",
		Long: `Remove a closed task from Buddy's active engine state, remove its git worktree by default,
and append an audit record to task history.

By default, refuses to clean tasks whose status is not 'closed' or 'done', and safely removes
the task's git worktree (refusing uncommitted changes without --force, while ignoring Buddy's
internal artifacts such as .buddy-setup.log). Pass --keep-worktree (or --remove-worktree=false)
to preserve the worktree on disk.

Use --close to close the task first, or --force to remove tracking state without closing the
live window/thread or to force-remove dirty worktrees / unmerged branches.
Note: --force requires explicit user consent from the user in the current conversation.

Cleaning state updates Buddy's local tracking (~/.buddy/state/<engine>.json) and history log;
it does NOT delete T3 threads from the T3 UI or delete local git branches unless --delete-branch
is explicitly passed.`,
		Example: `  buddy-ctl task clean -p buddy -t feat-auth --reason "merged PR #42"
  buddy-ctl task clean -p buddy -t feat-auth --close --reason "done and verified"
  buddy-ctl task clean -p buddy -t feat-auth --keep-worktree --reason "keeping branch checkout"
  buddy-ctl task clean -p buddy -t feat-auth --dry-run`,
		RunE: func(cmd *cobra.Command, args []string) error {
			engName := resolveActiveEngine(engineName)
			if strings.TrimSpace(reason) == "" {
				reason = "cleaned via CLI"
			}

			if keepWorktree && cmd.Flags().Changed("remove-worktree") && removeWorktree {
				return fmt.Errorf("conflicting flags: --keep-worktree cannot be combined with --remove-worktree=true")
			}
			shouldRemoveWorktree := removeWorktree && !keepWorktree

			if allClosed {
				if taskSlug != "" {
					return fmt.Errorf("--task (-t) cannot be combined with --all-closed")
				}
				return runCleanAllClosed(cmd, engName, projectName, reason, dryRun, pruneEmptyProject, shouldRemoveWorktree, deleteBranch, force)
			}

			if projectName == "" || taskSlug == "" {
				return fmt.Errorf("both --project (-p) and --task (-t) are required (or pass --all-closed)")
			}

			if dryRun {
				return runCleanDryRun(cmd, engName, projectName, taskSlug, reason, force, closeFirst, pruneEmptyProject, shouldRemoveWorktree, deleteBranch)
			}

			// If --close is requested and the task is not yet closed, close the live surface
			// before acquiring the state flock.
			closedViaFlag := false
			if closeFirst {
				st, err := state.LoadStateForEngine(engName)
				if err != nil {
					return err
				}
				if proj, pErr := st.FindProject(projectName); pErr == nil {
					if t, tErr := proj.FindTask(taskSlug); tErr == nil && !isCleanableStatus(t.Status) {
						targetEng := t.GetEngine()
						if t.WindowID != "" {
							eng, err := getEngine(targetEng)
							if err != nil {
								return err
							}
							if err := eng.Close(cmd.Context(), proj.RexSessionID, t.WindowID); err != nil {
								return err
							}
						}
						closedViaFlag = true
					}
				}
			}

			// Remove the task's worktree by default (unless --keep-worktree / --remove-worktree=false)
			// BEFORE deleting state so dirty/unmerged refusals keep the task tracked for safe recovery.
			var wtRes *worktree.RemoveResult
			if shouldRemoveWorktree {
				st, loadErr := state.LoadStateForEngine(engName)
				if loadErr != nil {
					return loadErr
				}
				if proj, pErr := st.FindProject(projectName); pErr == nil {
					if t, tErr := proj.FindTask(taskSlug); tErr == nil && t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
						wasActive := !isCleanableStatus(t.Status)
						if wasActive && !force && !closeFirst {
							return fmt.Errorf("task '%s/%s' has status '%s' (not closed); run 'buddy-ctl task close -p %s -t %s' first, or pass --close / --force",
								proj.Name, t.TaskSlug, t.Status, proj.Name, t.TaskSlug)
						}
						var rmErr error
						wtRes, rmErr = removeTaskWorktree(cmd.Context(), engName, *proj, *t, deleteBranch, force, false)
						if rmErr != nil {
							return rmErr
						}
					}
				}
			}

			var (
				cleanedRec        state.HistoryRecord
				alreadyCleanedRec *state.HistoryRecord
				prunedProject     bool
			)

			err := state.MutateStateForEngine(engName, func(s *state.State) error {
				proj, pErr := s.FindProject(projectName)
				if pErr != nil {
					if rec, hErr := state.FindRecentHistoryRecord(projectName, taskSlug, engName); hErr == nil && rec != nil {
						alreadyCleanedRec = rec
						return errAlreadyCleaned
					}
					return fmt.Errorf("task '%s' not found in project '%s' (and no history record exists)", taskSlug, projectName)
				}

				t, tErr := proj.FindTask(taskSlug)
				if tErr != nil {
					if rec, hErr := state.FindRecentHistoryRecord(proj.Name, taskSlug, engName); hErr == nil && rec != nil {
						alreadyCleanedRec = rec
						return errAlreadyCleaned
					}
					return fmt.Errorf("task '%s' not found in project '%s' (and no history record exists)", taskSlug, proj.Name)
				}

				if closedViaFlag && !isCleanableStatus(t.Status) {
					t.Status = "closed"
					t.LastSummary = "Task closed via CLI"
					t.UpdatedAt = state.NowISO()
				}

				wasActive := !isCleanableStatus(t.Status)
				if wasActive && !force {
					return fmt.Errorf("task '%s/%s' has status '%s' (not closed); run 'buddy-ctl task close -p %s -t %s' first, or pass --close / --force",
						proj.Name, t.TaskSlug, t.Status, proj.Name, t.TaskSlug)
				}

				wasForced := force && wasActive
				if wasForced {
					fmt.Fprintf(cmd.ErrOrStderr(),
						"WARN: force-cleaning non-closed task '%s/%s' (status=%s, reason=%q) without closing live surface\n",
						proj.Name, t.TaskSlug, t.Status, reason)
				}

				rec := state.NewHistoryRecord(*proj, *t, reason, wasForced)
				if err := state.AppendHistoryRecord(rec); err != nil {
					return err
				}
				cleanedRec = rec

				delete(proj.Tasks, t.TaskSlug)
				if pruneEmptyProject && len(proj.Tasks) == 0 && len(proj.UntrackedWindows) == 0 {
					delete(s.Projects, proj.Name)
					prunedProject = true
				} else {
					s.Projects[proj.Name] = *proj
				}

				removeSeenEntry(engName, proj.Name+"/"+t.TaskSlug)
				return nil
			})

			if errors.Is(err, errAlreadyCleaned) && alreadyCleanedRec != nil {
				resp := map[string]any{
					"status":     "already_cleaned",
					"project":    alreadyCleanedRec.Project,
					"task":       alreadyCleanedRec.TaskSlug,
					"engine":     alreadyCleanedRec.Engine,
					"cleaned_at": alreadyCleanedRec.Ts,
					"cleanup_id": alreadyCleanedRec.CleanupID,
				}
				return encodeJSON(cmd, resp)
			}
			if err != nil {
				return err
			}

			resp := map[string]any{
				"status":         "cleaned",
				"project":        cleanedRec.Project,
				"task":           cleanedRec.TaskSlug,
				"engine":         cleanedRec.Engine,
				"final_status":   cleanedRec.FinalStatus,
				"forced":         cleanedRec.Forced,
				"pruned_project": prunedProject,
				"cleanup_id":     cleanedRec.CleanupID,
				"history_path":   state.GetHistoryPath(),
			}
			if wtRes != nil {
				resp["worktree_removed"] = wtRes.Removed
				resp["branch_deleted"] = wtRes.BranchDeleted
			}
			return encodeJSON(cmd, resp)
		},
	}

	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Project name or path")
	cmd.Flags().StringVarP(&taskSlug, "task", "t", "", "Task slug")
	cmd.Flags().StringVarP(&reason, "reason", "r", "cleaned via CLI", "Brief reason for cleanup recorded in history")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Allow cleaning non-closed tasks without closing live surface (requires explicit user consent)")
	cmd.Flags().BoolVar(&closeFirst, "close", false, "Close the task via the engine before cleaning if not already closed")
	cmd.Flags().BoolVar(&allClosed, "all-closed", false, "Clean all tasks with status 'closed' or 'done' (all projects, or scoped by -p)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be cleaned without modifying state or history")
	cmd.Flags().BoolVar(&pruneEmptyProject, "prune-empty-project", false, "Remove the project entry from state when no tasks or untracked windows remain")
	cmd.Flags().BoolVar(&removeWorktree, "remove-worktree", true, "Safely remove the task's git worktree when cleaning (refuses uncommitted changes without --force)")
	cmd.Flags().BoolVar(&keepWorktree, "keep-worktree", false, "Preserve the task's git worktree on disk when cleaning")
	cmd.Flags().BoolVar(&deleteBranch, "delete-branch", false, "Also delete the local worktree branch if merged (or with --force) when removing the worktree")
	cmd.Flags().StringVar(&engineName, "engine", "", "Execution engine (rex, herdr, t3, opencode)")

	return cmd
}

func runCleanDryRun(cmd *cobra.Command, engName, projectName, taskSlug, reason string, force, closeFirst, pruneEmptyProject, removeWorktree, deleteBranch bool) error {
	st, err := state.LoadStateForEngine(engName)
	if err != nil {
		return err
	}
	proj, pErr := st.FindProject(projectName)
	if pErr != nil {
		if rec, hErr := state.FindRecentHistoryRecord(projectName, taskSlug, engName); hErr == nil && rec != nil {
			return encodeJSON(cmd, map[string]any{
				"status":     "already_cleaned",
				"dry_run":    true,
				"project":    rec.Project,
				"task":       rec.TaskSlug,
				"engine":     rec.Engine,
				"cleaned_at": rec.Ts,
				"cleanup_id": rec.CleanupID,
			})
		}
		return fmt.Errorf("task '%s' not found in project '%s' (and no history record exists)", taskSlug, projectName)
	}

	t, tErr := proj.FindTask(taskSlug)
	if tErr != nil {
		if rec, hErr := state.FindRecentHistoryRecord(proj.Name, taskSlug, engName); hErr == nil && rec != nil {
			return encodeJSON(cmd, map[string]any{
				"status":     "already_cleaned",
				"dry_run":    true,
				"project":    rec.Project,
				"task":       rec.TaskSlug,
				"engine":     rec.Engine,
				"cleaned_at": rec.Ts,
				"cleanup_id": rec.CleanupID,
			})
		}
		return fmt.Errorf("task '%s' not found in project '%s' (and no history record exists)", taskSlug, proj.Name)
	}

	wasActive := !isCleanableStatus(t.Status)
	if wasActive && !force && !closeFirst {
		return fmt.Errorf("task '%s/%s' has status '%s' (not closed); run 'buddy-ctl task close -p %s -t %s' first, or pass --close / --force",
			proj.Name, t.TaskSlug, t.Status, proj.Name, t.TaskSlug)
	}

	rec := state.NewHistoryRecord(*proj, *t, reason, force && wasActive)
	if closeFirst && wasActive {
		rec.FinalStatus = "closed"
	}
	wouldPrune := pruneEmptyProject && len(proj.Tasks) <= 1 && len(proj.UntrackedWindows) == 0

	resp := map[string]any{
		"status":              "dry_run",
		"dry_run":             true,
		"project":             proj.Name,
		"task":                t.TaskSlug,
		"engine":              engName,
		"would_prune_project": wouldPrune,
		"record":              rec,
	}
	if t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
		resp["worktree_path"] = strings.TrimSpace(*t.WorktreePath)
		if removeWorktree {
			wtRes, rmErr := removeTaskWorktree(cmd.Context(), engName, *proj, *t, deleteBranch, force, true)
			if rmErr != nil {
				return rmErr
			}
			if wtRes != nil {
				resp["would_remove_worktree"] = wtRes.Removed
				resp["would_delete_branch"] = wtRes.BranchDeleted
			}
		} else {
			resp["would_remove_worktree"] = false
			resp["would_delete_branch"] = false
		}
	}

	return encodeJSON(cmd, resp)
}

func runCleanAllClosed(cmd *cobra.Command, engName, projectName, reason string, dryRun, pruneEmptyProject, removeWorktree, deleteBranch, force bool) error {
	type cleanedSummary struct {
		Project         string `json:"project"`
		Task            string `json:"task"`
		CleanupID       string `json:"cleanup_id"`
		WorktreeRemoved bool   `json:"worktree_removed,omitempty"`
		BranchDeleted   bool   `json:"branch_deleted,omitempty"`
	}
	type skippedSummary struct {
		Project      string `json:"project"`
		Task         string `json:"task"`
		WorktreePath string `json:"worktree_path,omitempty"`
		Error        string `json:"error"`
	}

	var (
		records        []state.HistoryRecord
		cleanedList    []cleanedSummary
		skippedList    []skippedSummary
		prunedProjects []string
	)

	collect := func(s *state.State) ([]string, map[string][]string, error) {
		var projNames []string
		if projectName != "" {
			p, err := s.FindProject(projectName)
			if err != nil {
				return nil, nil, err
			}
			projNames = []string{p.Name}
		} else {
			for pName := range s.Projects {
				projNames = append(projNames, pName)
			}
			sort.Strings(projNames)
		}

		tasksByProj := make(map[string][]string, len(projNames))
		for _, pName := range projNames {
			p := s.Projects[pName]
			var slugs []string
			for tSlug, tData := range p.Tasks {
				if isCleanableStatus(tData.Status) {
					slugs = append(slugs, tSlug)
				}
			}
			sort.Strings(slugs)
			if len(slugs) > 0 {
				tasksByProj[pName] = slugs
			}
		}
		return projNames, tasksByProj, nil
	}

	if dryRun {
		st, err := state.LoadStateForEngine(engName)
		if err != nil {
			return err
		}
		projNames, tasksByProj, err := collect(st)
		if err != nil {
			return err
		}
		for _, pName := range projNames {
			p := st.Projects[pName]
			slugs := tasksByProj[pName]
			cleanedInProj := 0
			for _, slug := range slugs {
				t := p.Tasks[slug]
				var wtRes *worktree.RemoveResult
				if removeWorktree && t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
					var rmErr error
					wtRes, rmErr = removeTaskWorktree(cmd.Context(), engName, p, t, deleteBranch, force, true)
					if rmErr != nil {
						skippedList = append(skippedList, skippedSummary{
							Project:      pName,
							Task:         slug,
							WorktreePath: strings.TrimSpace(*t.WorktreePath),
							Error:        rmErr.Error(),
						})
						continue
					}
				}
				rec := state.NewHistoryRecord(p, t, reason, false)
				records = append(records, rec)
				item := cleanedSummary{Project: pName, Task: slug, CleanupID: rec.CleanupID}
				if wtRes != nil {
					item.WorktreeRemoved = wtRes.Removed
					item.BranchDeleted = wtRes.BranchDeleted
				}
				cleanedList = append(cleanedList, item)
				cleanedInProj++
			}
			if pruneEmptyProject && len(p.Tasks)-cleanedInProj == 0 && len(p.UntrackedWindows) == 0 {
				prunedProjects = append(prunedProjects, pName)
			}
		}
		if cleanedList == nil {
			cleanedList = []cleanedSummary{}
		}
		if prunedProjects == nil {
			prunedProjects = []string{}
		}
		resp := map[string]any{
			"status":               "dry_run",
			"dry_run":              true,
			"all_closed":           true,
			"engine":               engName,
			"count":                len(cleanedList),
			"cleaned":              cleanedList,
			"would_prune_projects": prunedProjects,
		}
		if len(skippedList) > 0 {
			resp["skipped"] = skippedList
			resp["skipped_count"] = len(skippedList)
		}
		return encodeJSON(cmd, resp)
	}

	// Pre-remove worktrees before acquiring the state flock so dirty/unmerged refusals
	// keep affected tasks tracked in state while cleaning all safe tasks.
	stSnapshot, err := state.LoadStateForEngine(engName)
	if err != nil {
		return err
	}
	targetProjNames, targetTasksByProj, err := collect(stSnapshot)
	if err != nil {
		return err
	}

	wtResults := make(map[string]*worktree.RemoveResult)
	skippedKeys := make(map[string]bool)
	if removeWorktree {
		for _, pName := range targetProjNames {
			p := stSnapshot.Projects[pName]
			for _, slug := range targetTasksByProj[pName] {
				t := p.Tasks[slug]
				if t.WorktreePath == nil || strings.TrimSpace(*t.WorktreePath) == "" {
					continue
				}
				key := pName + "/" + slug
				wtRes, rmErr := removeTaskWorktree(cmd.Context(), engName, p, t, deleteBranch, force, false)
				if rmErr != nil {
					skippedKeys[key] = true
					skippedList = append(skippedList, skippedSummary{
						Project:      pName,
						Task:         slug,
						WorktreePath: strings.TrimSpace(*t.WorktreePath),
						Error:        rmErr.Error(),
					})
					continue
				}
				wtResults[key] = wtRes
			}
		}
	}

	err = state.MutateStateForEngine(engName, func(s *state.State) error {
		toDelete := make(map[string][]string)
		for _, pName := range targetProjNames {
			p, ok := s.Projects[pName]
			if !ok {
				continue
			}
			for _, slug := range targetTasksByProj[pName] {
				key := pName + "/" + slug
				if skippedKeys[key] {
					continue
				}
				t, exists := p.Tasks[slug]
				if !exists || !isCleanableStatus(t.Status) {
					continue
				}
				rec := state.NewHistoryRecord(p, t, reason, false)
				records = append(records, rec)
				item := cleanedSummary{Project: pName, Task: slug, CleanupID: rec.CleanupID}
				if wtRes := wtResults[key]; wtRes != nil {
					item.WorktreeRemoved = wtRes.Removed
					item.BranchDeleted = wtRes.BranchDeleted
				}
				cleanedList = append(cleanedList, item)
				toDelete[pName] = append(toDelete[pName], slug)
			}
		}
		if len(records) == 0 {
			return nil
		}

		if err := state.AppendHistoryRecords(records); err != nil {
			return err
		}

		for _, pName := range targetProjNames {
			p, ok := s.Projects[pName]
			if !ok {
				continue
			}
			for _, slug := range toDelete[pName] {
				delete(p.Tasks, slug)
				removeSeenEntry(engName, pName+"/"+slug)
			}
			if pruneEmptyProject && len(p.Tasks) == 0 && len(p.UntrackedWindows) == 0 {
				delete(s.Projects, pName)
				prunedProjects = append(prunedProjects, pName)
			} else {
				s.Projects[pName] = p
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	if cleanedList == nil {
		cleanedList = []cleanedSummary{}
	}
	if prunedProjects == nil {
		prunedProjects = []string{}
	}

	resp := map[string]any{
		"status":          "cleaned",
		"all_closed":      true,
		"engine":          engName,
		"count":           len(cleanedList),
		"cleaned":         cleanedList,
		"pruned_projects": prunedProjects,
		"history_path":    state.GetHistoryPath(),
	}
	if len(skippedList) > 0 {
		resp["skipped"] = skippedList
		resp["skipped_count"] = len(skippedList)
	}
	return encodeJSON(cmd, resp)
}

func encodeJSON(cmd *cobra.Command, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

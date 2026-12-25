package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/engine"
	"github.com/tortoise10h/buddy/internal/project"
	"github.com/tortoise10h/buddy/internal/state"
	"github.com/tortoise10h/buddy/internal/worktree"
)

type dispatchFlowInput struct {
	ProjectQuery   string
	TaskSlug       string
	Prompt         string
	AgentFlag      string
	ModelFlag      string
	EngineFlag     string
	WorktreeFlag   string
	NoWorktree     bool
	AllowDirtyMain bool
	BaseRef        string
	Branch         string
	Force          bool
	DryRun         bool
	SkipCollisions bool
	StatusLabel    string // "dispatched" or "started"
	ErrOut         io.Writer
}

type dispatchFlowOutput struct {
	Payload          map[string]any
	ProjectName      string
	TaskSlug         string
	EngineName       string
	Model            string
	WindowID         string
	AgentBlockID     string
	Cwd              string
	WorktreePath     string
	Branch           string
	WorktreeOwner    string
	PickedUp         bool
	PickupReason     string
	RecommendedWatch string
	UpdatedState     *state.State
}

func executeTaskDispatch(ctx context.Context, in dispatchFlowInput) (*dispatchFlowOutput, error) {
	cfg, err := config.LoadConfig()
	if err != nil {
		return nil, err
	}

	errOut := in.ErrOut
	if errOut == nil {
		errOut = os.Stderr
	}

	// 1. Resolve engine
	resEngine := engine.ResolveEngine(in.EngineFlag, os.Getenv, cfg)
	resEngine.WarnUnknownHost(os.Stderr)
	engineName := resEngine.EngineName
	eng, err := getEngine(engineName)
	if err != nil {
		return nil, err
	}

	reconcileActiveIfStale(ctx, engineName, defaultSyncTTL)

	st, err := state.LoadStateForEngine(engineName)
	if err != nil {
		return nil, err
	}

	// 2. Resolve project
	projName, projPath, err := project.ResolveProject(in.ProjectQuery, cfg, st)
	if err != nil {
		return nil, err
	}

	// 3. Resolve task slug
	slug := project.DeriveSlug(in.TaskSlug, in.Prompt, projName)

	// 4. Candidate collision guard (unless --force or skipped by batch)
	if !in.Force && !in.SkipCollisions {
		if candidates := findCandidateCollisions(st, projName, slug, in.Prompt); len(candidates) > 0 {
			return nil, formatCandidateCollisionError(projName, slug, candidates)
		}
	}

	// 5. Resolve worker agent / model for target engine
	resolved, err := resolveWorkerWithModel(engineName, in.AgentFlag, in.ModelFlag, cfg)
	if err != nil {
		return nil, err
	}

	// 6. Resolve worktree routing mode
	wtCfg := cfg.GetWorktreeConfig()
	mode, err := worktree.ParseRouteMode(in.WorktreeFlag, in.NoWorktree, wtCfg.Mode, cfg.UseWorktreeByDefault)
	if err != nil {
		return nil, err
	}
	if in.AllowDirtyMain && mode == worktree.ModeAlways && strings.TrimSpace(in.WorktreeFlag) != "" {
		return nil, fmt.Errorf("conflicting flags: --allow-dirty-main cannot be combined with --worktree=%s", in.WorktreeFlag)
	}

	// Determine engine worktree capability
	wtCap := engine.WorktreeManagedByBuddy
	if capEng, ok := eng.(engine.WorktreeCapable); ok {
		wtCap = capEng.WorktreeCapability()
	}

	// 7. Dry-run path: evaluate without locking or mutating disk/state
	if in.DryRun {
		decision, err := worktree.DecideRoute(ctx, worktree.RouteInput{
			Mode:           mode,
			State:          st,
			ProjectName:    projName,
			MainRepoPath:   projPath,
			AllowDirtyMain: in.AllowDirtyMain,
			DirtyIgnore:    wtCfg.DirtyIgnore,
		})
		if err != nil {
			return nil, err
		}
		if len(decision.DirtyFiles) > 0 || len(decision.IgnoredDirtyFiles) > 0 {
			summary := worktree.InspectDirtyDiff(ctx, projPath, 0)
			decision.DirtySummary = &summary
		}

		plan := map[string]any{
			"status":               "dry_run",
			"dry_run":              true,
			"project":              projName,
			"task":                 slug,
			"engine":               engineName,
			"agent":                resolved.AgentLabel,
			"routing":              decision,
			"can_allow_dirty_main": decision.Reason == "main_dirty",
			"cwd":                  projPath,
			"strategy":             string(wtCap),
		}
		if resolved.Model != "" {
			plan["model"] = resolved.Model
		}
		if decision.UseWorktree {
			baseOverride := in.BaseRef
			if baseOverride == "" {
				baseOverride = wtCfg.DefaultBase
			}
			baseRef, bErr := worktree.ResolveBaseRef(ctx, projPath, baseOverride)
			if bErr != nil {
				return nil, bErr
			}
			branch := worktree.DeriveBranchName(wtCfg.BranchPrefix, slug, in.Branch)
			targetPath, redirected, pErr := worktree.ResolveWorktreePath(state.GetBuddyDir(), wtCfg.Root, projName, slug)
			if pErr != nil {
				return nil, pErr
			}
			plan["base_ref"] = baseRef
			plan["branch"] = branch
			if wtCap == engine.WorktreeNativeEngine {
				plan["worktree_path"] = "(managed by " + engineName + ")"
				plan["worktree_owner"] = "engine"
			} else {
				plan["cwd"] = targetPath
				plan["worktree_path"] = targetPath
				plan["path_redirected"] = redirected
				if wtCap == engine.WorktreeNativeCustom {
					plan["worktree_owner"] = "engine"
				} else {
					plan["worktree_owner"] = "buddy"
				}
			}
		}

		return &dispatchFlowOutput{
			Payload:     plan,
			ProjectName: projName,
			TaskSlug:    slug,
			EngineName:  engineName,
			Model:       resolved.Model,
		}, nil
	}

	// 8. Live execution guarded by per-repo advisory flock so concurrent dispatches
	// do not race on the main-repo clean/idle check.
	var (
		decision     worktree.RouteDecision
		wtSpec       *engine.WorktreeSpec
		ports        map[string]int
		setupResult  *worktree.SetupResult
		effectiveCwd = projPath
		baseRef      string
		res          *engine.DispatchResult
		updatedState *state.State
	)

	repoLock := worktree.RepoLockPath(state.GetBuddyDir(), projPath)
	lockErr := state.WithLockFile(repoLock, func() error {
		// Reload latest engine state under lock to prevent main-repo races.
		latestState, loadErr := state.LoadStateForEngine(engineName)
		if loadErr != nil {
			latestState = st
		}
		st = latestState

		var decErr error
		decision, decErr = worktree.DecideRoute(ctx, worktree.RouteInput{
			Mode:           mode,
			State:          st,
			ProjectName:    projName,
			MainRepoPath:   projPath,
			AllowDirtyMain: in.AllowDirtyMain,
			DirtyIgnore:    wtCfg.DirtyIgnore,
		})
		if decErr != nil {
			return decErr
		}

		if decision.UseWorktree {
			baseOverride := in.BaseRef
			if baseOverride == "" {
				baseOverride = wtCfg.DefaultBase
			}
			var bErr error
			baseRef, bErr = worktree.ResolveBaseRef(ctx, projPath, baseOverride)
			if bErr != nil {
				return bErr
			}
			branch := worktree.DeriveBranchName(wtCfg.BranchPrefix, slug, in.Branch)
			targetPath, redirected, pErr := worktree.ResolveWorktreePath(state.GetBuddyDir(), wtCfg.Root, projName, slug)
			if pErr != nil {
				return pErr
			}
			if redirected {
				fmt.Fprintf(errOut, "[buddy] project %q collides with reserved ~/.buddy entry; placing worktree at %s\n", projName, targetPath)
			}

			switch wtCap {
			case engine.WorktreeNativeEngine:
				// Engine (e.g. T3) creates & owns the worktree natively using --worktree <base> --branch <branch>.
				wtSpec = &engine.WorktreeSpec{
					Enabled: true,
					Branch:  branch,
					BaseRef: baseRef,
					Created: false,
				}
			case engine.WorktreeNativeCustom:
				// Engine (e.g. OpenCode) supports native worktree creation at Buddy's target directory.
				_, allocPorts, allocErr := allocateTaskPorts(st, projPath, wtCfg)
				if allocErr == nil {
					ports = allocPorts
				}
				wtSpec = &engine.WorktreeSpec{
					Enabled: true,
					Path:    targetPath,
					Branch:  branch,
					BaseRef: baseRef,
					Created: false,
				}
				effectiveCwd = targetPath
			default:
				// Buddy-managed git worktree (rex, herdr, wezterm, etc.).
				activePaths := collectActiveWorktreePaths(st, projName)
				created, cErr := worktree.Create(ctx, worktree.CreateOptions{
					MainRepoPath:        projPath,
					TargetPath:          targetPath,
					Branch:              branch,
					ExplicitBranch:      strings.TrimSpace(in.Branch) != "",
					BaseRef:             baseRef,
					ActiveWorktreePaths: activePaths,
				})
				if cErr != nil {
					return fmt.Errorf("worktree creation failed: %w", cErr)
				}
				if created.Warning != "" {
					fmt.Fprintf(errOut, "[buddy] %s\n", created.Warning)
				}
				effectiveCwd = created.Path
				baseRef = created.BaseRef

				_, allocPorts, allocErr := allocateTaskPorts(st, projPath, wtCfg)
				if allocErr == nil {
					ports = allocPorts
				}

				if wtCfg.AutoSetup == nil || *wtCfg.AutoSetup {
					setupResult = worktree.RunSetup(ctx, worktree.SetupOptions{
						MainRepoPath:      projPath,
						WorktreePath:      created.Path,
						TaskSlug:          slug,
						CopyEnv:           wtCfg.CopyEnv,
						IgnoreEnv:         wtCfg.IgnoreEnv,
						Ports:             ports,
						EnableAPFSClone:   wtCfg.APFSClone == nil || *wtCfg.APFSClone,
						SkipDepInstall:    false,
						RunInstallCommand: true,
					})
				}

				wtSpec = &engine.WorktreeSpec{
					Enabled: true,
					Path:    created.Path,
					Branch:  created.Branch,
					BaseRef: created.BaseRef,
					Created: true,
				}
			}
		}

		// Dispatch via engine
		var dispErr error
		res, dispErr = eng.Dispatch(ctx, engine.DispatchRequest{
			ProjectName: projName,
			ProjectPath: projPath,
			Cwd:         effectiveCwd,
			TaskSlug:    slug,
			Prompt:      in.Prompt,
			Model:       resolved.Model,
			AgentCmd:    resolved.AgentCmd,
			Worktree:    wtSpec,
		})
		if dispErr != nil {
			return dispErr
		}

		// Coordinate env overlay setup for engine-native worktrees (e.g. OpenCode) without duplicating dep install.
		if decision.UseWorktree && wtSpec != nil && !wtSpec.Created && res.WorktreePath != "" && (wtCfg.AutoSetup == nil || *wtCfg.AutoSetup) {
			skipDep := res.WorktreeOwner == "engine"
			setupResult = worktree.RunSetup(ctx, worktree.SetupOptions{
				MainRepoPath:      projPath,
				WorktreePath:      res.WorktreePath,
				TaskSlug:          slug,
				CopyEnv:           wtCfg.CopyEnv,
				IgnoreEnv:         wtCfg.IgnoreEnv,
				Ports:             ports,
				EnableAPFSClone:   !skipDep && (wtCfg.APFSClone == nil || *wtCfg.APFSClone),
				SkipDepInstall:    skipDep,
				RunInstallCommand: !skipDep,
			})
		}

		// Reconcile effective cwd, worktree path, branch, and owner from DispatchResult
		finalCwd := res.Cwd
		if finalCwd == "" {
			finalCwd = effectiveCwd
		}
		var wtPathPtr *string
		if res.WorktreePath != "" {
			p := res.WorktreePath
			wtPathPtr = &p
			finalCwd = p
		} else if wtSpec != nil && wtSpec.Enabled && wtSpec.Path != "" && wtCap != engine.WorktreeNativeEngine {
			p := wtSpec.Path
			wtPathPtr = &p
			finalCwd = p
		}

		var branchPtr *string
		if res.Branch != "" {
			b := res.Branch
			branchPtr = &b
		} else if wtSpec != nil && wtSpec.Enabled && wtSpec.Branch != "" {
			b := wtSpec.Branch
			branchPtr = &b
		} else if decision.CurrentBranch != "" {
			b := decision.CurrentBranch
			branchPtr = &b
		}

		wtOwner := res.WorktreeOwner
		if wtOwner == "" && wtPathPtr != nil {
			if wtCap == engine.WorktreeManagedByBuddy {
				wtOwner = "buddy"
			} else {
				wtOwner = "engine"
			}
		}

		preview := "Started via CLI"
		if in.Prompt != "" {
			preview = in.Prompt
			if len(preview) > 60 {
				preview = preview[:60] + "..."
			}
		}

		var initialPrompt *string
		if in.Prompt != "" {
			p := in.Prompt
			initialPrompt = &p
		}

		taskStatus := "running"
		taskSummary := preview
		if in.Prompt != "" && !res.PickedUp {
			taskStatus = "waiting_for_input"
			if res.PickupReason != "" {
				taskSummary = res.PickupReason
			}
		}

		if err := state.MutateStateForEngine(engineName, func(s *state.State) error {
			s.RecordTask(projName, projPath, res.SessionID, projName, state.TaskState{
				TaskSlug:      slug,
				Engine:        engineName,
				WindowID:      res.WindowID,
				WindowLabel:   slug,
				AgentBlockID:  res.BlockID,
				Agent:         resolved.AgentLabel,
				Model:         resolved.Model,
				Cwd:           finalCwd,
				WorktreePath:  wtPathPtr,
				Branch:        branchPtr,
				WorktreeOwner: wtOwner,
				BaseRef:       baseRef,
				Ports:         ports,
				Status:        taskStatus,
				Origin:        "buddy",
				InitialPrompt: initialPrompt,
				LastSummary:   taskSummary,
			})
			updatedState = s
			return nil
		}); err != nil {
			return fmt.Errorf("failed to record task in state: %w", err)
		}

		effectiveCwd = finalCwd
		return nil
	})
	if lockErr != nil {
		return nil, lockErr
	}

	recWatch := computeRecommendedWatch(updatedState)
	activeInProj := collectActiveTasksInProject(updatedState, projName)

	statusLabel := in.StatusLabel
	if statusLabel == "" {
		statusLabel = "dispatched"
	}

	preview := in.Prompt
	if len(preview) > 60 {
		preview = preview[:60] + "..."
	}

	var recordedWT, recordedBranch, recordedOwner string
	if p, pErr := updatedState.FindProject(projName); pErr == nil {
		if t, tErr := p.FindTask(slug); tErr == nil {
			if t.WorktreePath != nil {
				recordedWT = *t.WorktreePath
			}
			if t.Branch != nil {
				recordedBranch = *t.Branch
			}
			recordedOwner = t.WorktreeOwner
		}
	}

	resp := map[string]any{
		"status":                  statusLabel,
		"project":                 projName,
		"task":                    slug,
		"engine":                  engineName,
		"picked_up":               res.PickedUp,
		"cwd":                     effectiveCwd,
		"routing":                 decision,
		"window_id":               res.WindowID,
		"agent_block_id":          res.BlockID,
		"agent":                   resolved.AgentLabel,
		"active_tasks_in_project": activeInProj,
		"recommended_watch":       recWatch,
	}
	if in.Prompt != "" {
		resp["preview"] = preview
	}
	if resolved.Model != "" {
		resp["model"] = resolved.Model
	}
	if res.PickupReason != "" {
		resp["pickup_reason"] = res.PickupReason
	}
	if recordedWT != "" {
		resp["worktree_path"] = recordedWT
	}
	if recordedBranch != "" {
		resp["branch"] = recordedBranch
	}
	if recordedOwner != "" {
		resp["worktree_owner"] = recordedOwner
	}
	if len(ports) > 0 {
		resp["ports"] = ports
	}
	if setupResult != nil {
		resp["setup"] = setupResult
	}

	return &dispatchFlowOutput{
		Payload:          resp,
		ProjectName:      projName,
		TaskSlug:         slug,
		EngineName:       engineName,
		Model:            resolved.Model,
		WindowID:         res.WindowID,
		AgentBlockID:     res.BlockID,
		Cwd:              effectiveCwd,
		WorktreePath:     recordedWT,
		Branch:           recordedBranch,
		WorktreeOwner:    recordedOwner,
		PickedUp:         res.PickedUp,
		PickupReason:     res.PickupReason,
		RecommendedWatch: recWatch,
		UpdatedState:     updatedState,
	}, nil
}

func collectActiveWorktreePaths(st *state.State, projName string) map[string]bool {
	paths := make(map[string]bool)
	if st == nil {
		return paths
	}
	p, ok := st.Projects[projName]
	if !ok {
		return paths
	}
	for _, t := range p.Tasks {
		if !isLiveOpenTaskStatus(t.Status) {
			continue
		}
		if t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
			paths[*t.WorktreePath] = true
		}
	}
	return paths
}

func allocateTaskPorts(st *state.State, mainRepoPath string, wtCfg config.WorktreeConfig) (int, map[string]int, error) {
	basePort := wtCfg.PortBase
	step := wtCfg.PortStep
	portVars := []string{"PORT", "VITE_PORT"}

	manifestPath := filepath.Join(mainRepoPath, ".wt", "setup.toml")
	if m, err := worktree.ParseSetupManifest(manifestPath); err == nil && m != nil {
		if len(m.Ports.Vars) > 0 {
			portVars = m.Ports.Vars
		}
		if m.Ports.Base > 0 {
			basePort = m.Ports.Base
		}
		if m.Ports.Step > 0 {
			step = m.Ports.Step
		}
	}

	return worktree.AllocatePorts(worktree.PortAllocOptions{
		BuddyDir:    state.GetBuddyDir(),
		ActiveState: st,
		PortVars:    portVars,
		BasePort:    basePort,
		Step:        step,
	})
}

func removeTaskWorktree(ctx context.Context, engName string, proj state.ProjectState, t state.TaskState, deleteBranch, force, dryRun bool) (*worktree.RemoveResult, error) {
	if t.WorktreePath == nil || strings.TrimSpace(*t.WorktreePath) == "" {
		return nil, nil
	}
	wtPath := strings.TrimSpace(*t.WorktreePath)
	branch := ""
	if t.Branch != nil {
		branch = strings.TrimSpace(*t.Branch)
	}

	// For OpenCode-owned native worktrees (when not dry-run and not deleting branch via git),
	// prefer OpenCode's DELETE /api/worktree so OpenCode Desktop's inventory stays in sync.
	if !dryRun && t.WorktreeOwner == "engine" && engName == "opencode" {
		if eng, err := getEngine(engName); err == nil {
			if capEng, ok := eng.(engine.WorktreeCapable); ok {
				// Remove untracked Buddy internal artifacts (e.g., .buddy-setup.log) if the
				// worktree is otherwise clean so engine-native removal succeeds without --force.
				if _, statErr := os.Stat(wtPath); statErr == nil {
					wtInfo := worktree.InspectMainRepo(ctx, wtPath)
					if realDirty, artifacts := worktree.FilterInternalArtifacts(wtInfo.DirtyEntries); len(realDirty) == 0 && wtInfo.InProgressOp == "" {
						for _, relPath := range artifacts {
							_ = os.Remove(filepath.Join(wtPath, filepath.FromSlash(relPath)))
						}
					}
				}
				if err := capEng.RemoveWorktree(ctx, proj.RexSessionID, proj.ProjectPath, wtPath, force); err != nil {
					return nil, err
				}
				res := &worktree.RemoveResult{Removed: true, Pruned: true}
				if deleteBranch && branch != "" {
					// Handle optional branch deletion cleanly via git after engine removed the worktree.
					branchRes, bErr := worktree.Remove(ctx, worktree.RemoveOptions{
						MainRepoPath: proj.ProjectPath,
						WorktreePath: wtPath,
						Branch:       branch,
						BaseRef:      t.BaseRef,
						DeleteBranch: true,
						Force:        force,
					})
					if bErr != nil {
						return res, bErr
					}
					res.BranchDeleted = branchRes.BranchDeleted
				}
				return res, nil
			}
		}
	}

	return worktree.Remove(ctx, worktree.RemoveOptions{
		MainRepoPath: proj.ProjectPath,
		WorktreePath: wtPath,
		Branch:       branch,
		BaseRef:      t.BaseRef,
		DeleteBranch: deleteBranch,
		Force:        force,
		DryRun:       dryRun,
	})
}

func formatEnvPrefixedCmd(ports map[string]int, cmdStr string) string {
	if len(ports) == 0 || strings.TrimSpace(cmdStr) == "" {
		return cmdStr
	}
	keys := make([]string, 0, len(ports))
	for k := range ports {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if ports[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", k, ports[k]))
		}
	}
	if len(parts) == 0 {
		return cmdStr
	}
	return strings.Join(parts, " ") + " " + cmdStr
}

func encodePrettyJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

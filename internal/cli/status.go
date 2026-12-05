package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/engine"
	"github.com/tortoise10h/buddy/internal/state"
)

func newStatusCmd() *cobra.Command {
	var (
		formatStr   string
		projectName string
		syncLive    bool
		noSync      bool
		flagEngine  string
		allEngines  bool
	)

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show tracked projects and tasks from cache",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, _ := config.LoadConfig()
			res := engine.ResolveEngine(flagEngine, os.Getenv, cfg)

			if !noSync {
				enginesToSync := []string{res.EngineName}
				if allEngines {
					enginesToSync = state.KnownEngines()
				}
				for _, engName := range enginesToSync {
					if syncLive {
						reconcileActiveNow(cmd.Context(), engName)
					} else {
						reconcileActiveIfStale(cmd.Context(), engName, defaultSyncTTL)
					}
				}
			}

			var st *state.State
			var err error
			untrackedEngine := make(map[string]string)
			projectEngine := make(map[string]string)
			if allEngines {
				st = &state.State{
					Version:  1,
					Projects: make(map[string]state.ProjectState),
				}
				engines, listErr := state.ListStateEngines()
				if listErr != nil {
					return listErr
				}
				for _, engName := range engines {
					engState, loadErr := state.LoadStateForEngine(engName)
					if loadErr != nil {
						return loadErr
					}
					if engState.UpdatedAt > st.UpdatedAt {
						st.UpdatedAt = engState.UpdatedAt
					}
					if st.BuddySessionID == "" && engState.BuddySessionID != "" {
						st.BuddySessionID = engState.BuddySessionID
					}
					for pName, pData := range engState.Projects {
						for _, uw := range pData.UntrackedWindows {
							untrackedEngine[pName+"\x00"+uw.WindowID] = engName
						}
						existing, exists := st.Projects[pName]
						if !exists {
							pCopy := pData
							pCopy.Tasks = make(map[string]state.TaskState, len(pData.Tasks))
							for k, v := range pData.Tasks {
								pCopy.Tasks[k] = v
							}
							st.Projects[pName] = pCopy
							projectEngine[pName] = engName
							continue
						}
						if existing.RexSessionID == "" && pData.RexSessionID != "" {
							existing.RexSessionID = pData.RexSessionID
							existing.RexSessionLabel = pData.RexSessionLabel
							projectEngine[pName] = engName
						}
						if existing.Tasks == nil {
							existing.Tasks = make(map[string]state.TaskState)
						}
						for k, v := range pData.Tasks {
							existing.Tasks[k] = v
						}
						st.Projects[pName] = existing
					}
				}
			} else {
				st, err = state.LoadStateForEngine(res.EngineName)
				if err != nil {
					return err
				}
			}

			projects := st.Projects
			if projectName != "" {
				matched, err := st.FindProject(projectName)
				if err != nil {
					return err
				}
				projects = map[string]state.ProjectState{
					matched.Name: *matched,
				}
			}

			format := strings.ToLower(formatStr)
			if format == "" || format == "json" {
				hostBlock := map[string]any{
					"detected": res.HostInfo.Kind,
					"engine":   res.EngineName,
					"source":   res.Source,
					"signals":  res.HostInfo.Signals,
				}
				resp := map[string]any{
					"version":          st.Version,
					"host":             hostBlock,
					"buddy_session_id": st.BuddySessionID,
					"updated_at":       st.UpdatedAt,
					"last_synced_at":   st.LastSyncedAt,
					"projects":         projects,
				}
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}

			if format == "brief" {
				fmt.Printf("Host: %s | Engine: %s (source: %s)\n", res.HostInfo.Kind, res.EngineName, res.Source)
				var lines []string
				for pName, pData := range projects {
					if len(pData.Tasks) == 0 && len(pData.UntrackedWindows) == 0 {
						lines = append(lines, fmt.Sprintf("%s: No active tasks (session: %s)", pName, pData.RexSessionID))
						continue
					}
					for tSlug, tData := range pData.Tasks {
						agent := tData.Agent
						if agent == "" {
							agent = "agy"
						}
						wtSeg := ""
						if loc := formatTaskLocation(tData); loc != "main" {
							wtSeg = " | " + loc
						}
						if tData.Model != "" && tData.Model != agent {
							lines = append(lines, fmt.Sprintf("• %s/%s [%s | %s | %s%s]: %s", pName, tSlug, agent, tData.Model, tData.Status, wtSeg, tData.LastSummary))
						} else {
							lines = append(lines, fmt.Sprintf("• %s/%s [%s | %s%s]: %s", pName, tSlug, agent, tData.Status, wtSeg, tData.LastSummary))
						}
					}
					for _, uw := range pData.UntrackedWindows {
						lines = append(lines, fmt.Sprintf("• %s/%s [untracked | %s]: %s (window: %s)", pName, uw.Label, uw.DetectedStatus, uw.Summary, uw.WindowID))
					}
				}
				if len(lines) == 0 {
					fmt.Println("No active projects or tasks.")
				} else {
					fmt.Println(strings.Join(lines, "\n"))
				}
				return nil
			}

			// Table format
			fmt.Printf("Host: %s | Engine: %s (source: %s)\n", res.HostInfo.Kind, res.EngineName, res.Source)
			fmt.Printf("%-16s %-20s %-8s %-8s %-18s %-16s %s\n", "PROJECT", "TASK", "AGENT", "ENGINE", "LOCATION", "STATUS", "SUMMARY")
			fmt.Println(strings.Repeat("-", 98))
			for pName, pData := range projects {
				if len(pData.Tasks) == 0 && len(pData.UntrackedWindows) == 0 {
					projEng := res.EngineName
					if allEngines {
						if mapped, ok := projectEngine[pName]; ok && mapped != "" {
							projEng = mapped
						}
					}
					fmt.Printf("%-16s %-20s %-8s %-8s %-18s %-16s %s\n", pName, "(none)", "-", "-", "-", "idle", engineDisplayName(projEng)+" session: "+pData.RexSessionID)
					continue
				}
				for tSlug, tData := range pData.Tasks {
					agent := tData.Agent
					if agent == "" {
						agent = "agy"
					}
					if tData.Model != "" && tData.Model != agent {
						agent = fmt.Sprintf("%s (%s)", agent, tData.Model)
					}
					eng := tData.GetEngine()
					loc := formatTaskLocation(tData)
					if len(loc) > 18 {
						loc = loc[:15] + "..."
					}
					summary := tData.LastSummary
					if len(summary) > 40 {
						summary = summary[:40] + "..."
					}
					fmt.Printf("%-16s %-20s %-8s %-8s %-18s %-16s %s\n", pName, tSlug, agent, eng, loc, tData.Status, summary)
				}
				for _, uw := range pData.UntrackedWindows {
					summary := uw.Summary
					if len(summary) > 40 {
						summary = summary[:40] + "..."
					}
					uwEng := res.EngineName
					if allEngines {
						if mapped, ok := untrackedEngine[pName+"\x00"+uw.WindowID]; ok && mapped != "" {
							uwEng = mapped
						}
					}
					fmt.Printf("%-16s %-20s %-8s %-8s %-18s %-16s %s\n", pName, uw.Label, "user", uwEng, "main", "untracked:"+uw.DetectedStatus, summary)
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVarP(&formatStr, "format", "f", "json", "Output format: json, brief, table")
	cmd.Flags().StringVarP(&projectName, "project", "p", "", "Filter by project name")
	cmd.Flags().BoolVar(&syncLive, "sync", false, "Reconcile cache with live engine sessions and windows")
	cmd.Flags().BoolVar(&noSync, "no-sync", false, "Skip automatic TTL reconciliation")
	cmd.Flags().StringVar(&flagEngine, "engine", "", "Execution engine (rex, herdr, t3, opencode)")
	cmd.Flags().BoolVar(&allEngines, "all-engines", false, "Show state across all engines")

	return cmd
}

func formatTaskLocation(t state.TaskState) string {
	if t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
		if t.Branch != nil && strings.TrimSpace(*t.Branch) != "" {
			return "wt:" + strings.TrimSpace(*t.Branch)
		}
		return "wt:" + filepath.Base(*t.WorktreePath)
	}
	return "main"
}

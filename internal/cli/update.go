package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/setup"
	"github.com/tortoise10h/buddy/internal/update"
)

func newUpdateCmd() *cobra.Command {
	var (
		checkOnly       bool
		targetVersion   string
		dryRun          bool
		force           bool
		skipSetup       bool
		allowUnverified bool
		assumeYes       bool
		jsonOutput      bool
		startupNotice   bool
		refreshCache    bool
	)

	cmd := &cobra.Command{
		Use:     "update",
		Aliases: []string{"upgrade"},
		Short:   "Check for new Buddy releases and upgrade buddy-ctl and managed assets",
		Long: `Check GitHub Releases for a newer Buddy version and upgrade buddy-ctl atomically.

Downloads the matching OS/arch binary, verifies its SHA256 checksum, replaces buddy-ctl in place,
and runs the new binary's silent 'setup --upgrade' to refresh managed assets in ~/.buddy/ while
preserving user customizations.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, stop := signal.NotifyContext(baseCtx, os.Interrupt, syscall.SIGTERM)
			defer stop()

			if startupNotice {
				notice, _ := update.StartupNotice(update.StartupOptions{
					CurrentVersion: Version,
				})
				if notice != "" {
					fmt.Fprint(cmd.OutOrStdout(), notice)
				}
				return nil
			}

			if refreshCache {
				_ = update.RefreshCache(ctx, update.RefreshOptions{
					CurrentVersion: Version,
				})
				return nil
			}

			var progressOut io.Writer
			if !jsonOutput {
				progressOut = cmd.OutOrStdout()
			}

			_ = assumeYes // non-interactive by default; accepted for scripting ergonomics

			res, err := update.Run(ctx, update.Options{
				CurrentVersion:  Version,
				TargetVersion:   targetVersion,
				CheckOnly:       checkOnly,
				DryRun:          dryRun,
				Force:           force,
				SkipSetup:       skipSetup,
				AllowUnverified: allowUnverified,
				ProgressOut:     progressOut,
			})
			if err != nil {
				return err
			}

			if jsonOutput {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(res)
			}

			printUpdateSummary(cmd.OutOrStdout(), res, skipSetup)
			return nil
		},
	}

	cmd.Flags().BoolVar(&checkOnly, "check", false, "Check current vs. latest release without modifying files")
	cmd.Flags().StringVar(&targetVersion, "version", "", "Install a specific release tag (e.g. v0.7.0)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview planned binary and asset changes without writing files")
	cmd.Flags().BoolVar(&force, "force", false, "Reinstall even if already on target version and allow backing up + overwriting customized managed files")
	cmd.Flags().BoolVar(&skipSetup, "skip-setup", false, "Upgrade binary only; skip refreshing managed assets")
	cmd.Flags().BoolVar(&allowUnverified, "allow-unverified", false, "Allow installing a legacy release that does not publish checksums.txt")
	cmd.Flags().BoolVarP(&assumeYes, "yes", "y", false, "Run non-interactively (default behavior)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output machine-readable JSON result")

	// Hidden internal hooks used by bin/buddy for zero-latency startup checks.
	cmd.Flags().BoolVar(&startupNotice, "startup-notice", false, "Internal: print cached startup update notice and spawn background refresh if stale")
	cmd.Flags().BoolVar(&refreshCache, "refresh-cache", false, "Internal: fetch latest release metadata and update local cache")
	_ = cmd.Flags().MarkHidden("startup-notice")
	_ = cmd.Flags().MarkHidden("refresh-cache")

	return cmd
}

func printUpdateSummary(w io.Writer, res *update.Result, skipSetup bool) {
	home, _ := os.UserHomeDir()

	switch res.Status {
	case "up_to_date":
		fmt.Fprintf(w, "✔ buddy-ctl is up to date (%s)\n", res.CurrentVersion)
		return

	case "update_available":
		fmt.Fprintf(w, "Update available: %s → %s\n", res.CurrentVersion, res.LatestVersion)
		if res.ReleaseURL != "" {
			fmt.Fprintf(w, "Release: %s\n", res.ReleaseURL)
		}
		fmt.Fprintln(w, "Run 'buddy update' to upgrade.")
		return

	case "dev_build":
		fmt.Fprintf(w, "ℹ Running dev build (%s). Latest GitHub release: %s\n", res.CurrentVersion, res.LatestVersion)
		if res.ReleaseURL != "" {
			fmt.Fprintf(w, "Release: %s\n", res.ReleaseURL)
		}
		fmt.Fprintf(w, "Run 'buddy update' to switch to %s, or 'bash install.sh --build' to rebuild from source.\n", res.LatestVersion)
		return

	case "dry_run":
		fmt.Fprintln(w, "ℹ Dry run (no files modified):")
		fmt.Fprintf(w, "  • Version:   %s → %s\n", res.CurrentVersion, res.TargetVersion)
		fmt.Fprintf(w, "  • Asset:     %s\n", res.AssetName)
		fmt.Fprintf(w, "  • Binary:    %s\n", setup.FormatHomePath(res.BinaryPath, home))
		if res.LauncherPath != "" {
			fmt.Fprintf(w, "  • Launcher:  %s\n", setup.FormatHomePath(res.LauncherPath, home))
		}
		if res.ChecksumVerified {
			fmt.Fprintln(w, "  • Checksum:  verified via checksums.txt")
		} else if res.ChecksumWarning != "" {
			fmt.Fprintf(w, "  • Checksum:  %s\n", res.ChecksumWarning)
		}
		if !skipSetup {
			fmt.Fprintln(w, "  • Post-step: buddy-ctl setup --upgrade")
		}
		return

	case "updated":
		if res.ChecksumVerified {
			fmt.Fprintln(w, "✔ Verified SHA256 checksum")
		} else if res.ChecksumWarning != "" {
			fmt.Fprintf(w, "⚠ %s\n", res.ChecksumWarning)
		}
		fmt.Fprintf(w, "✔ Updated %s (%s → %s)\n", setup.FormatHomePath(res.BinaryPath, home), res.CurrentVersion, res.TargetVersion)
		if res.Setup != nil && res.Setup.Provision != nil && len(res.Setup.Provision.Actions) > 0 {
			fmt.Fprintln(w, "✔ Refreshed managed assets:")
			for _, a := range res.Setup.Provision.Actions {
				icon := "✔"
				if a.Status == "preserved" || a.Status == "skipped" {
					icon = "ℹ"
				}
				line := fmt.Sprintf("  %s %s (%s)", icon, setup.FormatHomePath(a.Path, home), a.Status)
				if a.Detail != "" {
					line += " — " + a.Detail
				}
				fmt.Fprintln(w, line)
			}
		} else if skipSetup {
			fmt.Fprintln(w, "ℹ Skipped managed asset refresh (--skip-setup)")
		}
	}
}

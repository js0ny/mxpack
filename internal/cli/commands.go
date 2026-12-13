package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/js0ny/mxpack/internal/config"
	"github.com/js0ny/mxpack/internal/lockfile"
	"github.com/js0ny/mxpack/internal/matrix"
	"github.com/js0ny/mxpack/internal/pack"
	mxsync "github.com/js0ny/mxpack/internal/sync"
	"github.com/js0ny/mxpack/internal/validate"
)

func newInitCmd(app *App) *cobra.Command {
	var (
		dir      string
		roomID   string
		roomName string
		schema   string
		force    bool
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a new mxpack GitOps repository layout",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if dir == "" {
				dir = "."
			}
			absDir, err := filepath.Abs(dir)
			if err != nil {
				return err
			}
			if schema != "" {
				if _, err := pack.TargetEventTypes(schema); err != nil {
					return err
				}
			}
			cfgPath := filepath.Join(absDir, config.DefaultConfigFilename)
			if !force {
				if _, err := os.Stat(cfgPath); err == nil {
					return fmt.Errorf("%s already exists (pass --force to overwrite)", cfgPath)
				}
			}
			packsDir := filepath.Join(absDir, "packs")
			if err := os.MkdirAll(packsDir, 0o755); err != nil {
				return fmt.Errorf("create packs directory: %w", err)
			}

			tpl := config.DefaultTemplate(app.Homeserver, roomID, roomName, schema, "packs")
			if err := os.WriteFile(cfgPath, []byte(tpl), 0o644); err != nil {
				return fmt.Errorf("write %s: %w", cfgPath, err)
			}

			// Create a starter .gitignore if absent so local .env files are not committed accidentally.
			gitignorePath := filepath.Join(absDir, ".gitignore")
			if _, err := os.Stat(gitignorePath); errors.Is(err, os.ErrNotExist) {
				const starterGitignore = ".env\n.env.*\n!.env.example\n"
				if err := os.WriteFile(gitignorePath, []byte(starterGitignore), 0o644); err != nil {
					return fmt.Errorf("write %s: %w", gitignorePath, err)
				}
			}

			app.Logger.Info("cli.init", "initialized %s and %s", cfgPath, packsDir)
			if app.JSONOutput {
				return writeJSON(app.Stdout, map[string]string{
					"config_path": cfgPath,
					"packs_dir":   packsDir,
				})
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&dir, "dir", ".", "target directory to initialize")
	f.StringVar(&roomID, "room-id", "", "initial Matrix room ID (!room:server)")
	f.StringVar(&roomName, "room-name", "stickers", "logical name for the initial room")
	f.StringVar(&schema, "schema", config.DefaultSchema, `default event schema ("legacy", "stable", or "both")`)
	f.BoolVar(&force, "force", false, "overwrite existing mxpack.toml")

	return cmd
}

func newValidateCmd(app *App) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate mxpack.toml, pack manifests, images, and Matrix PDU size budget offline",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			repo, err := app.loadRepoConfig()
			if err != nil {
				return err
			}
			res := validate.Repository(repo)

			if app.JSONOutput {
				payload := struct {
					Valid    bool             `json:"valid"`
					Errors   int              `json:"errors"`
					Warnings int              `json:"warnings"`
					Issues   []validate.Issue `json:"issues"`
				}{
					Valid:    !res.HasErrors(),
					Errors:   res.ErrorCount(),
					Warnings: res.WarningCount(),
					Issues:   res.Issues,
				}
				if payload.Issues == nil {
					payload.Issues = []validate.Issue{}
				}
				if err := writeJSON(app.Stdout, payload); err != nil {
					return err
				}
			} else if len(res.Issues) > 0 {
				writeValidateText(app.Stdout, res)
			}

			if res.HasErrors() {
				return &ExitError{Code: 1, Printed: true, Err: fmt.Errorf("validation failed with %d error(s)", res.ErrorCount())}
			}
			return nil
		},
	}
	return cmd
}

func newPlanCmd(app *App) *cobra.Command {
	var (
		roomFilter       string
		pruneFlag        bool
		reuploadForeign  bool
		detailedExitCode bool
	)

	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Compare local packs against remote Matrix room state without making changes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			repo, err := app.loadRepoConfig()
			if err != nil {
				return err
			}
			hs, tok, err := app.resolveOnlineCreds(repo)
			if err != nil {
				return err
			}
			lf, err := lockfile.Load(repo.LockfilePath())
			if err != nil {
				return err
			}

			var prunePtr *bool
			if cmd.Flags().Changed("prune") {
				prunePtr = &pruneFlag
			}

			client := matrix.NewClient(hs, tok, app.Logger)
			plan, err := mxsync.Plan(context.Background(), mxsync.PlanOptions{
				Config:          repo,
				Homeserver:      hs,
				Client:          client,
				Lock:            lf,
				RoomFilter:      roomFilter,
				Prune:           prunePtr,
				ReuploadForeign: reuploadForeign,
				Logger:          app.Logger,
			})
			if err != nil {
				return err
			}

			if app.JSONOutput {
				if err := writeJSON(app.Stdout, plan); err != nil {
					return err
				}
			} else {
				writePlanText(app.Stdout, plan)
			}

			if detailedExitCode && plan.HasChanges() {
				return &ExitError{Code: 2, Printed: true}
			}
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&roomFilter, "room", "", "restrict plan to a single room by name or ID")
	f.BoolVar(&pruneFlag, "prune", false, "include deletions for unmanaged packs and retired schema events")
	f.BoolVar(&reuploadForeign, "reupload-foreign", false, "plan re-uploading media hosted on foreign homeservers")
	f.BoolVar(&detailedExitCode, "detailed-exitcode", false, "exit 0 if no changes, 1 on error, 2 if changes are pending")

	return cmd
}

func newApplyCmd(app *App) *cobra.Command {
	var (
		roomFilter      string
		pruneFlag       bool
		pruneLock       bool
		dryRun          bool
		reuploadForeign bool
		concurrency     int
	)

	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Upload new media, sync room image pack state events, and update mxpack.lock.json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if concurrency < 1 {
				return fmt.Errorf("--concurrency must be >= 1 (got %d)", concurrency)
			}
			repo, err := app.loadRepoConfig()
			if err != nil {
				return err
			}
			hs, tok, err := app.resolveOnlineCreds(repo)
			if err != nil {
				return err
			}
			lf, err := lockfile.Load(repo.LockfilePath())
			if err != nil {
				return err
			}

			var prunePtr *bool
			if cmd.Flags().Changed("prune") {
				prunePtr = &pruneFlag
			}

			client := matrix.NewClient(hs, tok, app.Logger)
			res, err := mxsync.Apply(context.Background(), mxsync.ApplyOptions{
				PlanOptions: mxsync.PlanOptions{
					Config:          repo,
					Homeserver:      hs,
					Client:          client,
					Lock:            lf,
					RoomFilter:      roomFilter,
					Prune:           prunePtr,
					ReuploadForeign: reuploadForeign,
					Logger:          app.Logger,
				},
				LockfilePath: repo.LockfilePath(),
				DryRun:       dryRun,
				PruneLock:    pruneLock,
				Concurrency:  concurrency,
			})
			if err != nil {
				return err
			}

			if app.JSONOutput {
				return writeJSON(app.Stdout, res)
			}
			writeApplyText(app.Stdout, res)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&roomFilter, "room", "", "restrict apply to a single room by name or ID")
	f.BoolVar(&pruneFlag, "prune", false, "delete unmanaged packs and retired schema events from rooms")
	f.BoolVar(&pruneLock, "prune-lock", false, "remove unreferenced media hashes from mxpack.lock.json after apply")
	f.BoolVar(&dryRun, "dry-run", false, "compute and display the plan without uploading media or writing state")
	f.BoolVar(&reuploadForeign, "reupload-foreign", false, "re-upload media whose locked mxc:// belongs to a foreign homeserver")
	f.IntVar(&concurrency, "concurrency", 4, "maximum concurrent media uploads")

	return cmd
}

func newPullCmd(app *App) *cobra.Command {
	var (
		roomFilter   string
		roomID       string
		packsDir     string
		preferSchema string
		concurrency  int
	)

	cmd := &cobra.Command{
		Use:   "pull",
		Short: "Export existing Matrix room image packs into local packs/ and mxpack.lock.json",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if concurrency < 1 {
				return fmt.Errorf("--concurrency must be >= 1 (got %d)", concurrency)
			}
			var repo *config.RepoConfig
			var lockPath string

			if app.ConfigPath != "" {
				// Explicit --config must succeed.
				var err error
				repo, err = app.loadRepoConfig()
				if err != nil {
					return err
				}
				lockPath = repo.LockfilePath()
			} else {
				loaded, err := config.LoadRepo(config.DefaultConfigFilename)
				if err == nil {
					repo = loaded
					lockPath = repo.LockfilePath()
				} else if roomID == "" {
					if errors.Is(err, os.ErrNotExist) {
						return errors.New("mxpack.toml not found; pass --room-id to bootstrap from a room or run `mxpack init`")
					}
					return err
				} else {
					baseDir := "."
					if packsDir != "" {
						absPacks, aerr := filepath.Abs(packsDir)
						if aerr != nil {
							return aerr
						}
						baseDir = filepath.Dir(absPacks)
					}
					lockPath = filepath.Join(baseDir, config.DefaultLockFilename)
				}
			}

			hs, tok, err := app.resolveOnlineCreds(repo)
			if err != nil {
				return err
			}
			lf, err := lockfile.Load(lockPath)
			if err != nil {
				return err
			}

			client := matrix.NewClient(hs, tok, app.Logger)
			res, err := mxsync.Pull(context.Background(), mxsync.PullOptions{
				Config:       repo,
				Homeserver:   hs,
				Client:       client,
				Lock:         lf,
				LockfilePath: lockPath,
				RoomFilter:   roomFilter,
				RoomID:       roomID,
				PacksDir:     packsDir,
				PreferSchema: preferSchema,
				Concurrency:  concurrency,
				Logger:       app.Logger,
			})
			if err != nil {
				return err
			}

			if app.JSONOutput {
				return writeJSON(app.Stdout, res)
			}
			writePullText(app.Stdout, res)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&roomFilter, "room", "", "pull only a single configured room by name or ID")
	f.StringVar(&roomID, "room-id", "", "Matrix room ID to pull directly (bootstraps mxpack.toml if absent)")
	f.StringVar(&packsDir, "packs-dir", "packs", "target packs directory when using --room-id")
	f.StringVar(&preferSchema, "prefer-schema", "stable", `preferred event type when both exist ("stable" or "legacy")`)
	f.IntVar(&concurrency, "concurrency", 4, "maximum concurrent media downloads")

	return cmd
}

func newLockCmd(app *App) *cobra.Command {
	lockCmd := &cobra.Command{
		Use:   "lock",
		Short: "Inspect and maintain mxpack.lock.json",
	}

	var allHomeservers bool
	pruneCmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove media hashes from mxpack.lock.json that are no longer referenced by any pack",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			repo, err := app.loadRepoConfig()
			if err != nil {
				return err
			}
			targetHS := ""
			if !allHomeservers {
				ov, err := app.overridesFor(repo)
				if err != nil {
					return err
				}
				targetHS = config.ResolveHomeserver(repo, ov)
			}

			lfPath := repo.LockfilePath()
			lf, err := lockfile.Load(lfPath)
			if err != nil {
				return err
			}

			used := mxsync.CollectAllRepoHashes(repo)
			pruned := lf.Prune(targetHS, used)
			if len(pruned) > 0 {
				if err := lf.Save(lfPath); err != nil {
					return err
				}
			}

			if app.JSONOutput {
				if pruned == nil {
					pruned = []lockfile.PrunedEntry{}
				}
				return writeJSON(app.Stdout, map[string]any{
					"lockfile": lfPath,
					"pruned":   pruned,
					"count":    len(pruned),
				})
			}
			writeLockPruneText(app.Stdout, pruned)
			return nil
		},
	}
	pruneCmd.Flags().BoolVar(&allHomeservers, "all-homeservers", false, "prune unused entries across all homeservers in the lockfile")

	lockCmd.AddCommand(pruneCmd)
	return lockCmd
}

func newVersionCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print mxpack version",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if app.JSONOutput {
				return writeJSON(app.Stdout, map[string]string{"version": Version})
			}
			_, err := fmt.Fprintf(app.Stdout, "mxpack %s\n", Version)
			return err
		},
	}
}

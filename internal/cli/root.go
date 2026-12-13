package cli

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/js0ny/mxpack/internal/config"
	"github.com/js0ny/mxpack/internal/logging"
)

// Version is overridden at build time via -ldflags.
var Version = "dev"

// ExitError signals a specific process exit code.
type ExitError struct {
	Code    int
	Err     error
	Printed bool // True when the diagnostic was already emitted to output/stderr.
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error {
	return e.Err
}

// App wires together CLI global options, streams, and logger.
type App struct {
	Stdout io.Writer
	Stderr io.Writer

	ConfigPath      string
	Homeserver      string
	AccessTokenFile string
	JSONOutput      bool
	Verbose         int
	Quiet           int

	Logger *logging.Logger
}

// Execute builds and runs the root Cobra command, returning the process exit code.
func Execute(args []string, stdout, stderr io.Writer) int {
	app := &App{
		Stdout: stdout,
		Stderr: stderr,
	}
	cmd := NewRootCmd(app)
	cmd.SetArgs(args)

	err := cmd.Execute()
	if err == nil {
		return 0
	}

	suppress := app.Quiet >= 2 || (app.Logger != nil && app.Logger.SuppressAll())

	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		if !suppress && !exitErr.Printed && exitErr.Err != nil {
			_, _ = fmt.Fprintf(stderr, "error: %v\n", exitErr.Err)
		}
		if exitErr.Code == 0 {
			return 1
		}
		return exitErr.Code
	}

	if !suppress {
		_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
	}
	return 1
}

// NewRootCmd constructs the mxpack Cobra command tree.
func NewRootCmd(app *App) *cobra.Command {
	if app.Stdout == nil {
		app.Stdout = os.Stdout
	}
	if app.Stderr == nil {
		app.Stderr = os.Stderr
	}

	root := &cobra.Command{
		Use:           "mxpack",
		Short:         "Declarative GitOps CLI for Matrix Image Packs (MSC2545 / v1.19)",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			logger, err := logging.New(logging.Options{
				Verbose: app.Verbose,
				Quiet:   app.Quiet,
				Stderr:  app.Stderr,
			})
			app.Logger = logger
			if app.Quiet >= 2 {
				app.Stdout = io.Discard
				app.Stderr = io.Discard
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
			}
			if err != nil {
				return &ExitError{Code: 1, Err: err}
			}
			return nil
		},
	}

	root.SetOut(app.Stdout)
	root.SetErr(app.Stderr)

	pf := root.PersistentFlags()
	pf.StringVar(&app.ConfigPath, "config", "", "path to repository config file (default ./mxpack.toml)")
	pf.StringVar(&app.Homeserver, "homeserver", "", "Matrix homeserver URL override")
	pf.StringVar(&app.AccessTokenFile, "access-token-file", "", "path to file containing Matrix access token")
	pf.BoolVar(&app.JSONOutput, "json", false, "output machine-readable JSON to stdout")
	pf.CountVarP(&app.Verbose, "verbose", "v", "increase log verbosity (-v INFO, -vv DEBUG)")
	pf.CountVarP(&app.Quiet, "quiet", "q", "reduce output (-q ERROR logs only, -qq suppress all output)")

	root.AddCommand(
		newInitCmd(app),
		newValidateCmd(app),
		newPlanCmd(app),
		newApplyCmd(app),
		newPullCmd(app),
		newLockCmd(app),
		newVersionCmd(app),
	)

	// Enable Cobra's built-in `completion` command for bash/zsh/fish/powershell.
	root.CompletionOptions.DisableDefaultCmd = false

	return root
}

func (app *App) loadRepoConfig() (*config.RepoConfig, error) {
	return config.LoadRepo(app.ConfigPath)
}

func (app *App) overridesFor(repo *config.RepoConfig) (config.Overrides, error) {
	dir := "."
	if repo != nil && repo.RepoDir != "" {
		dir = repo.RepoDir
	}
	dotenv, err := config.LoadDotenv(dir)
	if err != nil {
		return config.Overrides{}, err
	}
	if dotenv != nil && app.Logger != nil {
		app.Logger.Debug("config.dotenv", "loaded %s (%d variable(s))", dotenv.Path, len(dotenv.Values))
	}
	return config.Overrides{
		Homeserver:      app.Homeserver,
		AccessTokenFile: app.AccessTokenFile,
		Dotenv:          dotenv,
	}, nil
}

func (app *App) resolveOnlineCreds(repo *config.RepoConfig) (string, string, error) {
	ov, err := app.overridesFor(repo)
	if err != nil {
		return "", "", err
	}
	hs := config.ResolveHomeserver(repo, ov)
	if hs == "" {
		return "", "", errors.New("no Matrix homeserver configured (set --homeserver, MXPACK_HOMESERVER, .env, or matrix.homeserver in mxpack.toml)")
	}
	tok, err := config.ResolveAccessToken(repo, ov)
	if err != nil {
		return "", "", err
	}
	return hs, tok, nil
}

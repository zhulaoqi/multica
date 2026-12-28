package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var updateDownloadTimeout = cli.DefaultUpdateDownloadTimeout
var updateNoRestart bool

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update multica to the latest version",
	RunE:  runUpdate,
}

func init() {
	updateCmd.Flags().DurationVar(&updateDownloadTimeout, "download-timeout", cli.DefaultUpdateDownloadTimeout, "Maximum time to wait for the release archive download")
	updateCmd.Flags().BoolVar(&updateNoRestart, "no-restart", false, "Replace the binary without restarting the daemon")
}

func runUpdate(cmd *cobra.Command, _ []string) error {
	if err := requireHumanLocalCommand("update"); err != nil {
		return err
	}
	if updateDownloadTimeout <= 0 {
		return fmt.Errorf("download timeout must be greater than zero")
	}

	fmt.Fprintf(os.Stderr, "Current version: %s (commit: %s, built: %s)\n", version, commit, date)

	cfg, _ := cli.LoadCLIConfigForProfile(resolveProfile(cmd))
	if base := cli.DeploymentReleaseBase(cfg.AppURL, cfg.ServerURL); base != "" {
		return runDeploymentUpdate(cmd, base)
	}

	latest, err := cli.FetchLatestRelease()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not check latest version: %v\n", err)
	} else {
		latestVer := strings.TrimPrefix(latest.TagName, "v")
		currentVer := strings.TrimPrefix(version, "v")
		if currentVer == latestVer {
			fmt.Fprintln(os.Stderr, "Already up to date.")
			return nil
		}
		fmt.Fprintf(os.Stderr, "Latest version:  %s\n\n", latest.TagName)
	}

	if cli.IsBrewInstall() {
		fmt.Fprintln(os.Stderr, "Updating via Homebrew...")
		output, err := cli.UpdateViaBrew()
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", output)
			return fmt.Errorf("brew upgrade failed: %w\nYou can try manually: brew upgrade multica-ai/tap/multica", err)
		}
		fmt.Fprintln(os.Stderr, "Update complete.")
		return restartDaemonAfterUpdate(cmd)
	}

	if latest == nil {
		return fmt.Errorf("could not determine latest version; check the configured release source")
	}
	targetVersion := latest.TagName
	fmt.Fprintf(os.Stderr, "Downloading %s from the configured release source...\n", targetVersion)
	output, err := cli.UpdateViaDownloadWithTimeout(targetVersion, updateDownloadTimeout)
	if err != nil {
		return fmt.Errorf("update failed: %w", err)
	}
	fmt.Fprintf(os.Stderr, "%s\nUpdate complete.\n", output)
	return restartDaemonAfterUpdate(cmd)
}

func runDeploymentUpdate(cmd *cobra.Command, base string) error {
	asset, err := cli.FetchDeploymentAsset(base)
	if err != nil {
		return fmt.Errorf("check deployment release: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Latest version:  %s\n", asset.Version)

	targets, daemonRunning, err := deploymentUpdateTargets(cmd)
	if err != nil {
		return err
	}
	for _, target := range targets {
		fmt.Fprintf(os.Stderr, "Will replace %s\n", target)
	}

	binariesCurrent := deploymentAlreadyCurrent(targets, asset.Version)
	if binariesCurrent && (!daemonRunning || daemonVersionMatches(cmd, asset.Version)) {
		fmt.Fprintln(os.Stderr, "Already up to date.")
		return nil
	}

	wasRunning := false
	if daemonRunning && !updateNoRestart {
		if err := runDaemonStop(cmd, nil); err != nil {
			return err
		}
		wasRunning = true
	}

	if !binariesCurrent {
		fmt.Fprintf(os.Stderr, "Downloading %s from %s...\n", asset.Name, base)
		_, binary, err := cli.DownloadDeploymentBinary(base, updateDownloadTimeout)
		if err != nil {
			if wasRunning {
				_ = runDaemonStart(cmd, nil)
			}
			return fmt.Errorf("update failed: %w", err)
		}
		for _, target := range targets {
			if err := cli.InstallBinary(target, binary); err != nil {
				if wasRunning {
					_ = runDaemonStart(cmd, nil)
				}
				return fmt.Errorf("replace %s: %w", target, err)
			}
			if err := cli.VerifyBinaryVersion(target, asset.Version); err != nil {
				if wasRunning {
					_ = runDaemonStart(cmd, nil)
				}
				return err
			}
			fmt.Fprintf(os.Stderr, "Replaced %s\n", target)
		}
	}

	if updateNoRestart || !wasRunning {
		fmt.Fprintf(os.Stderr, "Update complete: %s\n", asset.Version)
		return nil
	}
	if err := runDaemonStart(cmd, nil); err != nil {
		return fmt.Errorf("updated binaries, but daemon restart failed: %w", err)
	}
	if !daemonVersionMatches(cmd, asset.Version) {
		return fmt.Errorf("daemon restarted, but its version is not %s", asset.Version)
	}
	fmt.Fprintf(os.Stderr, "Update complete: %s\n", asset.Version)
	return nil
}

func deploymentUpdateTargets(cmd *cobra.Command) ([]string, bool, error) {
	current, err := cliCurrentExecutable()
	if err != nil {
		return nil, false, err
	}
	profile := resolveProfile(cmd)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	health := checkDaemonHealthOnPort(ctx, resolveHealthPort(profile))
	daemonPath := ""
	running := daemonAlive(health)
	if running {
		pid := 0
		if raw, ok := health["pid"].(float64); ok {
			pid = int(raw)
		}
		if pid > 0 {
			daemonPath, err = cli.ProcessExecutable(pid)
			if err != nil {
				return nil, false, fmt.Errorf("find daemon executable: %w", err)
			}
		}
	}
	targets, err := cli.CollectUpdateTargets(current, daemonPath, os.Getenv("PATH"))
	if err != nil {
		return nil, false, err
	}
	return targets, running, nil
}

func deploymentAlreadyCurrent(targets []string, want string) bool {
	for _, target := range targets {
		if err := cli.VerifyBinaryVersion(target, want); err != nil {
			return false
		}
	}
	return len(targets) > 0
}

func daemonVersionMatches(cmd *cobra.Command, want string) bool {
	profile := resolveProfile(cmd)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	health := checkDaemonHealthOnPort(ctx, resolveHealthPort(profile))
	got, _ := health["cli_version"].(string)
	return daemonAlive(health) && got == want
}

func cliCurrentExecutable() (string, error) {
	path, err := daemonExecutable()
	if err != nil {
		return "", err
	}
	return path, nil
}

func restartDaemonAfterUpdate(cmd *cobra.Command) error {
	if updateNoRestart {
		return nil
	}
	profile := resolveProfile(cmd)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	health := checkDaemonHealthOnPort(ctx, resolveHealthPort(profile))
	if !daemonAlive(health) {
		return nil
	}
	return runDaemonRestart(cmd, nil)
}

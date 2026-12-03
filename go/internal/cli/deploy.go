package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/lucataco/cloudex/go/internal/api"
	"github.com/lucataco/cloudex/go/internal/cloudflare"
	"github.com/lucataco/cloudex/go/internal/config"
	"github.com/lucataco/cloudex/go/internal/deploy"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func newDeployCmd(opts *options) *cobra.Command {
	var accountID, previewDomain, image string
	var skipCheck, yes, noOpen bool
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Install or update Cloudex in your Cloudflare account",
		Long: "Install Cloudex in your Cloudflare account, or update it. It needs Workers Paid\n" +
			"($5/month) and an API token, read from $CLOUDFLARE_API_TOKEN or asked for.\n" +
			"Create the token with this link, which pre-fills the permissions:\n\n  " + deploy.TokenURL + "\n\n" +
			"Preview links need a domain in the same account: --preview-domain example.dev.\n" +
			"Running deploy again updates the API and image and keeps your sandboxes, your API\n" +
			"key and your preview domain. On another computer, run cloudex login instead.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			token, err := cloudflareToken(cmd, "cloudex deploy", !noOpen)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "Deploying Cloudex:")
			ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Minute)
			defer cancel()
			res, err := deploy.Run(ctx, deploy.Options{
				Token: token, AccountID: firstNonEmpty(accountID, os.Getenv("CLOUDFLARE_ACCOUNT_ID")),
				PreviewDomain: previewDomain, PreviewDomainSet: cmd.Flags().Changed("preview-domain"),
				RememberedPreviewDomain: cfg.PreviewZone, Image: image,
				ExistingURL: cfg.APIURL, ExistingKey: cfg.APIKey, ExistingAccountID: cfg.AccountID,
				Confirm: func(q string) bool { return yes || confirm(cmd, q) },
				// Save the key as soon as the Worker holds it, so an interrupted
				// deploy, or a failed check, doesn't lose it.
				OnInstalled: func(res deploy.Result) error {
					// Another deployment's sandboxes aren't this one's; the same one at a
					// new workers.dev address keeps them.
					if res.APIURL != cfg.APIURL && res.AccountID != cfg.AccountID {
						cfg.Current = ""
					}
					cfg.APIURL, cfg.APIKey, cfg.AccountID, cfg.PreviewZone = res.APIURL, res.APIKey, res.AccountID, res.PreviewZone
					return cfg.Save()
				},
				SkipCheck: skipCheck, Log: cmd.ErrOrStderr(),
			})
			if err != nil {
				return err
			}
			// What a first deploy without a domain or R2 leaves off, and the way
			// round it, where a newcomer looks: at the end.
			previews := "on *." + res.PreviewZone
			if res.PreviewZone == "" {
				previews = "off. Turn them on with cloudex deploy --preview-domain <a domain in this account>; until then cloudex ssh -L reaches a port"
			}
			backups := "on"
			if !res.Backups {
				backups = "off. Turn on R2 in the Cloudflare dashboard, then run cloudex deploy again; stop, resume and forks work without it"
			}
			if opts.json {
				fmt.Fprintln(cmd.ErrOrStderr(), "Create a sandbox with: cloudex new")
				return writeJSON(cmd.OutOrStdout(), map[string]any{"apiUrl": res.APIURL, "accountId": res.AccountID, "previewZone": res.PreviewZone, "backups": res.Backups})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "\nCloudex is running at %s.\nPreview links: %s.\nBackups and named saves: %s.\nCreate a sandbox with: cloudex new\n", res.APIURL, previews, backups)
			return nil
		},
	}
	cmd.Flags().StringVar(&accountID, "account-id", "", "Cloudflare account id (needed when the token reaches several)")
	cmd.Flags().StringVar(&previewDomain, "preview-domain", "", "a domain in the account to serve preview links on ('' turns them off)")
	cmd.Flags().StringVar(&image, "image", deploy.DefaultImage, "sandbox image to install")
	cmd.Flags().BoolVar(&skipCheck, "skip-check", false, "don't start a test sandbox after deploying")
	cmd.Flags().BoolVar(&yes, "yes", false, "replace the API key of an existing deployment without asking")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the token link without offering to open a browser")
	return cmd
}

func newUndeployCmd(opts *options) *cobra.Command {
	var accountID, previewDomain string
	var yes, noOpen bool
	cmd := &cobra.Command{
		Use:   "undeploy",
		Short: "Remove Cloudex from your Cloudflare account",
		Long: "Remove the resources cloudex deploy created in your Cloudflare account:\n" +
			"Worker cloudex-api (and its Durable Objects), container application\n" +
			"cloudex-api-sandbox, D1 database cloudex, R2 bucket cloudex-backups (if empty),\n" +
			"and Cloudex's preview route and wildcard DNS record. Also clears the saved\n" +
			"deployment from this computer's config.\n\n" +
			"Uses $CLOUDFLARE_API_TOKEN or asks for one with the same permissions as deploy.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			token, err := cloudflareToken(cmd, "cloudex undeploy", !noOpen)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "Removing Cloudex:")
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
			defer cancel()
			res, err := deploy.Undeploy(ctx, deploy.UndeployOptions{
				Token:                   token,
				AccountID:               firstNonEmpty(accountID, os.Getenv("CLOUDFLARE_ACCOUNT_ID"), cfg.AccountID),
				PreviewDomain:           previewDomain,
				RememberedPreviewDomain: cfg.PreviewZone,
				ExistingURL:             cfg.APIURL,
				ExistingKey:             cfg.APIKey,
				ExistingAccountID:       cfg.AccountID,
				Confirm: func(q string) bool {
					return yes || ask(cmd, fmt.Sprintf("\n%s\n\nRemove Cloudex? [y/N] ", q))
				},
				Log: cmd.ErrOrStderr(),
			})
			if err != nil {
				return err
			}
			cleared := false
			if cfg.AccountID == res.AccountID || (res.APIURL != "" && api.NormalizeURL(cfg.APIURL) == api.NormalizeURL(res.APIURL)) {
				cfg.APIURL, cfg.APIKey, cfg.AccountID, cfg.PreviewZone, cfg.Current = "", "", "", "", ""
				if err := cfg.Save(); err != nil {
					return err
				}
				cleared = true
			}
			if opts.json {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"accountId":           res.AccountID,
					"workerDeleted":       res.WorkerDeleted,
					"containerAppDeleted": res.ContainerAppDeleted,
					"databaseDeleted":     res.DatabaseDeleted,
					"bucketDeleted":       res.BucketDeleted,
					"bucketNotEmpty":      res.BucketNotEmpty,
					"configCleared":       cleared,
				})
			}
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, "\nCloudex has been removed from your Cloudflare account.")
			if cleared {
				fmt.Fprintln(out, "Cleared the saved deployment from this computer's config.")
			}
			fmt.Fprintln(out, "If you added Linux nodes, uninstall each host with: curl -fsSL https://cloudex.build/node | sudo bash -s -- --uninstall")
			return nil
		},
	}
	cmd.Flags().StringVar(&accountID, "account-id", "", "Cloudflare account id (needed when the token reaches several)")
	cmd.Flags().StringVar(&previewDomain, "preview-domain", "", "preview domain to clean up if the Worker is already gone")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "delete without asking for confirmation")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "print the token link without offering to open a browser")
	return cmd
}

// confirm asks whether to replace the key on the terminal; without one, the answer is no.
func confirm(cmd *cobra.Command, question string) bool {
	return ask(cmd, fmt.Sprintf("\n%s\n\nReplace the key? [y/N] ", question))
}

// ask puts a yes/no prompt on the terminal; without one, the answer is no.
func ask(cmd *cobra.Command, prompt string) bool {
	if !isTerminal(os.Stdin) {
		return false
	}
	fmt.Fprint(cmd.ErrOrStderr(), prompt)
	var answer string
	fmt.Fscanln(os.Stdin, &answer)
	return strings.EqualFold(strings.TrimSpace(answer), "y") || strings.EqualFold(strings.TrimSpace(answer), "yes")
}

// askDefaultYes treats an empty line (Enter) as yes on a terminal.
func askDefaultYes(cmd *cobra.Command, prompt string) bool {
	if !isTerminal(os.Stdin) {
		return false
	}
	fmt.Fprint(cmd.ErrOrStderr(), prompt)
	var answer string
	fmt.Fscanln(os.Stdin, &answer)
	a := strings.ToLower(strings.TrimSpace(answer))
	return a == "" || a == "y" || a == "yes"
}

func cloudflareToken(cmd *cobra.Command, command string, offerBrowser bool) (string, error) {
	if t := strings.TrimSpace(os.Getenv("CLOUDFLARE_API_TOKEN")); t != "" {
		return t, nil
	}
	if !isTerminal(os.Stdin) {
		return "", fmt.Errorf("%s needs a Cloudflare API token, and there is no terminal to ask for one on. Create one with the link below (pick the account, then Review token and Create token), then run:\n\n  export CLOUDFLARE_API_TOKEN=<the token>\n  %s\n\n%s", command, command, deploy.TokenURL)
	}
	w := cmd.ErrOrStderr()
	fmt.Fprintf(w, "Cloudex needs a Cloudflare API token (Workers, Containers and D1 are required; R2 for backups and DNS/Routes/Zone for preview links are optional).\nCreate one with the permissions pre-filled:\n\n  %s\n\n", deploy.TokenURL)
	if offerBrowser && askDefaultYes(cmd, "Open this link in your browser? [Y/n] ") {
		openBrowser(deploy.TokenURL)
		fmt.Fprintln(w, "Pick your account, choose Review token and Create token, then paste the token below.")
	}
	fmt.Fprint(w, "Paste the token (it isn't shown): ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(w)
	if err != nil {
		return "", err
	}
	if t := strings.TrimSpace(string(b)); t != "" {
		return t, nil
	}
	return "", errors.New("no token given")
}

func newDoctorCmd(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check this computer and your deployment for problems",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := cmd.OutOrStdout()
			problems := 0
			check := func(ok bool, good, bad string) {
				if ok {
					fmt.Fprintln(w, "ok   ", good)
				} else {
					problems++
					fmt.Fprintln(w, "fix  ", bad)
				}
			}
			_, err := exec.LookPath("ssh")
			check(err == nil, "ssh is installed", "install an OpenSSH client; cloudex ssh, scp and prompt use it")

			cfg, client, err := opts.load()
			notConfigured := ""
			if err != nil {
				notConfigured = err.Error()
			}
			check(err == nil, "a deployment is configured", notConfigured)
			if err == nil {
				version := "?"
				h, err := client.Health(cmd.Context())
				if err == nil {
					version = h.Version
				}
				check(err == nil, fmt.Sprintf("the API at %s answers (version %s)", client.BaseURL, version),
					fmt.Sprintf("the API at %s doesn't answer: %v", client.BaseURL, err))
				if err == nil {
					if deploymentIsOlder(opts.version, h) {
						check(false, "", fmt.Sprintf("the deployment runs %s, older than this CLI (%s): run cloudex deploy to update it", h.Version, opts.version))
					}
					_, err := client.List(cmd.Context())
					bad := fmt.Sprintf("the API failed the key check: %v", err)
					if isUnauthorized(err) {
						bad = "the API rejected the key. " + keyAdvice(client.BaseURL)
					}
					check(err == nil, "the API key works", bad)
					if err == nil {
						nodeWarnings(cmd.Context(), client, h.Version, func(msg string) { fmt.Fprintln(w, "warn ", msg) })
						if ns, err := client.ListNodes(cmd.Context()); err == nil {
							role := ""
							if m, err := client.Me(cmd.Context()); err == nil {
								role = m.Role
							}
							for _, l := range directChecksFor(cmd.Context(), role, ns, readLocalNets(), plainDial) {
								fmt.Fprintln(w, map[bool]string{true: "ok   ", false: "warn "}[l.ok], l.msg)
							}
						}
					}
				}
			}
			if token := os.Getenv("CLOUDFLARE_API_TOKEN"); token != "" && cfg != nil && cfg.AccountID != "" {
				err := cloudflare.New(token).CheckContainers(cmd.Context(), cfg.AccountID)
				check(err == nil, "the account can run containers", fmt.Sprintf("containers: %v", err))
			}
			if problems > 0 {
				return exitError{1}
			}
			return nil
		},
	}
}

// nodeWarnings says what's wrong with the deployment's nodes (v0.2.2): ones
// offline, with an agent of another version, failing their isolation
// self-test, nearly out of disk, or with a clock more than 30 s off. Warnings
// only: a node can be off on purpose.
func nodeWarnings(ctx context.Context, client *api.Client, apiVersion string, warn func(string)) {
	ns, err := client.ListNodes(ctx)
	if err != nil {
		return // a deployment from before nodes, or a read token that can't
	}
	for _, n := range ns {
		name := clean(n.Name)
		switch n.State {
		case "pending":
			warn(fmt.Sprintf("node %s never joined: run the command cloudex node add %s printed on it, or remove it with cloudex node rm %s", name, name, name))
			continue
		case "revoked":
			continue
		case "offline":
			last := "never seen"
			if n.LastSeenAt != nil {
				last = "last seen " + ago(*n.LastSeenAt)
			}
			warn(fmt.Sprintf("node %s is offline (%s); its sandboxes can't run until its agent is back", name, last))
			continue
		}
		if n.Version != nil && apiVersion != "" && *n.Version != apiVersion && apiVersion != "dev" {
			warn(fmt.Sprintf("node %s runs agent %s and the deployment %s: run cloudex node upgrade %s for its pinned upgrade command", name, clean(*n.Version), apiVersion, name))
		}
		if n.Isolation != nil && n.Isolation.Firewall == "fail" && !n.Isolation.Unisolated {
			warn(fmt.Sprintf("node %s fails its isolation self-test, so it runs no sandboxes: cloudex node info %s says why", name, name))
		}
		if n.DiskFreeGB != nil && *n.DiskFreeGB < 15 {
			warn(fmt.Sprintf("node %s has %.0f GB of Docker disk free; it refuses new sandboxes under 10", name, *n.DiskFreeGB))
		}
		if d, err := client.GetNode(ctx, n.ID); err == nil && d.ClockSkewSec != nil && (*d.ClockSkewSec > 30 || *d.ClockSkewSec < -30) {
			warn(fmt.Sprintf("node %s's clock is %s; over 60 s its agent is refused: set its time with NTP", name, skewText(*d.ClockSkewSec)))
		}
	}
}

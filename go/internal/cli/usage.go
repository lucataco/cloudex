package cli

import (
	"fmt"
	"math"
	"text/tabwriter"
	"time"

	"github.com/lucataco/cloudex/go/internal/api"
	"github.com/spf13/cobra"
)

type sizeRate struct {
	vcpu   float64
	memGiB float64
	diskGB float64
}

// Cloudflare Containers list rates: memory $0.009/GiB-h, disk $0.000252/GB-h,
// active CPU $0.072/vCPU-h (PLAN.md §3.2).
var cloudflareSizeSpecs = map[string]sizeRate{
	"standard-1": {vcpu: 0.5, memGiB: 4, diskGB: 8},
	"standard-2": {vcpu: 1, memGiB: 6, diskGB: 12},
	"standard-3": {vcpu: 2, memGiB: 8, diskGB: 16},
	"standard-4": {vcpu: 4, memGiB: 12, diskGB: 20},
}

func hourlyCostUSD(size string, cpuDuty float64) float64 {
	spec, ok := cloudflareSizeSpecs[size]
	if !ok {
		spec = cloudflareSizeSpecs["standard-2"]
	}
	return spec.memGiB*0.009 + spec.diskGB*0.000252 + spec.vcpu*0.072*cpuDuty
}

type sandboxUsage struct {
	ID           string  `json:"id"`
	Name         *string `json:"name"`
	State        string  `json:"state"`
	Where        string  `json:"where"`
	Size         string  `json:"size,omitempty"`
	AwakeSeconds int64   `json:"awakeSeconds"`
	HourlyUSD    float64 `json:"hourlyUsd"`
	EstimatedUSD float64 `json:"estimatedUsd"`
}

type usageReport struct {
	CPUDuty         float64        `json:"cpuDuty"`
	RunningCF       int            `json:"runningCloudflare"`
	RunningNodes    int            `json:"runningNodes"`
	BurnRatePerHour float64        `json:"burnRatePerHourUsd"`
	EstimatedRunUSD float64        `json:"estimatedRunUsd"`
	Sandboxes       []sandboxUsage `json:"sandboxes"`
}

func buildUsageReport(list []api.Sandbox, now time.Time, cpuDuty float64) usageReport {
	rep := usageReport{CPUDuty: cpuDuty, Sandboxes: make([]sandboxUsage, 0, len(list))}
	nowMs := now.UnixMilli()
	for _, s := range list {
		onNode := s.OnNode()
		where := "cloudflare"
		if onNode != nil {
			where = clean(onNode.Name)
		}
		var awakeMs int64
		if s.StartedAt != nil {
			switch s.State {
			case "running", "stopping":
				if nowMs > *s.StartedAt {
					awakeMs = nowMs - *s.StartedAt
				}
			default:
				if s.StoppedAt != nil && *s.StoppedAt > *s.StartedAt {
					awakeMs = *s.StoppedAt - *s.StartedAt
				}
			}
		}
		var rate float64
		size := s.Size
		if onNode != nil {
			size = ""
			if s.State == "running" {
				rep.RunningNodes++
			}
		} else {
			rate = hourlyCostUSD(s.Size, cpuDuty)
			if s.State == "running" {
				rep.RunningCF++
				rep.BurnRatePerHour += rate
			}
		}
		est := rate * (float64(awakeMs) / float64(time.Hour/time.Millisecond))
		rep.EstimatedRunUSD += est
		rep.Sandboxes = append(rep.Sandboxes, sandboxUsage{
			ID:           s.ID,
			Name:         s.Name,
			State:        s.State,
			Where:        where,
			Size:         size,
			AwakeSeconds: awakeMs / 1000,
			HourlyUSD:    round4(rate),
			EstimatedUSD: round4(est),
		})
	}
	rep.BurnRatePerHour = round4(rep.BurnRatePerHour)
	rep.EstimatedRunUSD = round4(rep.EstimatedRunUSD)
	return rep
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func formatDurationShort(sec int64) string {
	if sec <= 0 {
		return "-"
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	if sec < 3600 {
		return fmt.Sprintf("%dm", sec/60)
	}
	return fmt.Sprintf("%dh %dm", sec/3600, (sec%3600)/60)
}

func newUsageCmd(opts *options) *cobra.Command {
	var cpuPercent int
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Estimate Cloudflare Containers spend for your current sandboxes",
		Long: "Estimate the hourly rate and current-run Cloudflare Containers cost for your\n" +
			"sandboxes using Cloudflare's published memory, disk and active-CPU rates.\n" +
			"Sandboxes on your own nodes have no Cloudflare container compute charge.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cpuPercent < 0 || cpuPercent > 100 {
				return fmt.Errorf("--cpu must be between 0 and 100 (got %d)", cpuPercent)
			}
			_, client, err := opts.load()
			if err != nil {
				return err
			}
			list, err := client.List(cmd.Context())
			if err != nil {
				return err
			}
			rep := buildUsageReport(list, time.Now(), float64(cpuPercent)/100.0)
			out := cmd.OutOrStdout()
			if opts.json {
				return writeJSON(out, rep)
			}
			if len(rep.Sandboxes) == 0 {
				fmt.Fprintln(out, "No sandboxes. Base plan: Cloudflare Workers Paid ($5/month).")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintf(tw, "SANDBOX\tSTATE\tWHERE\tSIZE\tSESSION\tRATE (%d%% CPU)\tEST. SESSION\n", cpuPercent)
			for _, s := range rep.Sandboxes {
				label := s.ID
				if s.Name != nil && *s.Name != "" {
					label = clean(*s.Name)
				}
				size := s.Size
				if size == "" {
					size = "-"
				}
				rateStr := "$0/h (node)"
				estStr := "$0.00"
				if s.Size != "" {
					rateStr = fmt.Sprintf("$%.3f/h", s.HourlyUSD)
					estStr = fmt.Sprintf("$%.3f", s.EstimatedUSD)
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					label, s.State, s.Where, size, formatDurationShort(s.AwakeSeconds), rateStr, estStr)
			}
			tw.Flush()
			fmt.Fprintf(out, "\nRunning on Cloudflare: %d ($%.3f/h now, ~$%.2f/day if left running)\n",
				rep.RunningCF, rep.BurnRatePerHour, rep.BurnRatePerHour*24)
			if rep.RunningNodes > 0 {
				fmt.Fprintf(out, "Running on nodes:      %d ($0 Cloudflare container compute)\n", rep.RunningNodes)
			}
			fmt.Fprintf(out, "Estimated sessions:    $%.3f (excludes Workers Paid $5/month base and included allowances)\n", rep.EstimatedRunUSD)
			return nil
		},
	}
	cmd.Flags().IntVar(&cpuPercent, "cpu", 20, "assumed average active CPU utilization percentage (0-100)")
	return cmd
}

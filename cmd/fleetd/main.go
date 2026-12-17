// Command fleetd is the optional Plane 3 cloud fleet autoscaler and worker lease daemon.
//
// Local-only users never build or run fleetd; cmd/gov remains 100% free of cloud/fleet imports.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/config"
	"github.com/vivekkhimani/t3-gov/internal/fleet"
	awshp "github.com/vivekkhimani/t3-gov/internal/fleet/hostprovider/aws"
	"github.com/vivekkhimani/t3-gov/internal/fleet/queue"
	ddbqueue "github.com/vivekkhimani/t3-gov/internal/fleet/queue/dynamodb"
	memqueue "github.com/vivekkhimani/t3-gov/internal/fleet/queue/memory"
)

var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

func main() {
	os.Exit(mainExit())
}

func mainExit() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(stdout)
		return 0
	}
	switch args[0] {
	case "version":
		return runVersion(args[1:], stdout, stderr)
	case "hub":
		return runHub(ctx, args[1:], stdout, stderr)
	case "worker":
		return runWorker(ctx, args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "fleetd: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `fleetd — Optional Plane 3 cloud fleet controller for t3-gov

Usage:
  fleetd <command> [flags]

Commands:
  version   Print build metadata
  hub       Run warm-standby autoscaler (wakes stopped workers, stops idle workers >30m)
  worker    Run pull-based lease worker gated by local govd headroom
`)
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "Emit JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	info := map[string]string{
		"binary":     "fleetd",
		"version":    version,
		"commit":     commit,
		"build_date": buildDate,
		"os":         runtime.GOOS,
		"arch":       runtime.GOARCH,
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(info)
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "fleetd %s (%s) %s/%s built %s\n", version, commit, runtime.GOOS, runtime.GOARCH, buildDate)
	return 0
}

func runHub(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(stderr)
	region := fs.String("region", os.Getenv("AWS_REGION"), "AWS region for EC2 HostProvider")
	table := fs.String("ddb-table", os.Getenv("T3GOV_QUEUE_TABLE"), "DynamoDB table name for queue depth inspection")
	interval := fs.Duration("interval", 15*time.Second, "Reconcile loop interval")
	idleStop := fs.Duration("idle-stop", 30*time.Minute, "Stop idle workers after this duration ($0 compute burn)")
	minWarm := fs.Int("min-warm", 0, "Minimum running hosts to keep warm")
	once := fs.Bool("once", false, "Run a single reconcile pass and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *region == "" {
		*region = "us-east-1"
	}

	hp, err := awshp.NewEC2Provider(awshp.Config{Region: *region})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fleetd hub: %v\n", err)
		return 1
	}
	var depth queue.DepthInspector
	if *table != "" {
		ddbQ, ddbErr := ddbqueue.New(ddbqueue.Config{Region: *region, TableName: *table})
		if ddbErr != nil {
			_, _ = fmt.Fprintf(stderr, "fleetd hub: %v\n", ddbErr)
			return 1
		}
		depth = ddbQ
	} else {
		depth = memqueue.New(time.Now)
	}
	ctrl, err := fleet.NewHubController(fleet.HubConfig{
		Provider:      hp,
		Queue:         depth,
		IdleStopAfter: *idleStop,
		MinWarmHosts:  *minWarm,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fleetd hub: %v\n", err)
		return 1
	}

	reconcile := func() int {
		rep, recErr := ctrl.ReconcileOnce(ctx)
		if recErr != nil {
			_, _ = fmt.Fprintf(stderr, "fleetd hub reconcile error: %v\n", recErr)
			return 1
		}
		_ = json.NewEncoder(stdout).Encode(rep)
		return 0
	}

	if *once {
		return reconcile()
	}

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		reconcile()
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
		}
	}
}

func runWorker(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	fs.SetOutput(stderr)
	hostID, _ := os.Hostname()
	hostFlag := fs.String("host-id", hostID, "Unique worker host identifier")
	sockFlag := fs.String("sock", "", "Path to local govd.sock (defaults to ~/.local/run/govd.sock)")
	region := fs.String("region", os.Getenv("AWS_REGION"), "AWS region for DynamoDB WorkQueue")
	table := fs.String("ddb-table", os.Getenv("T3GOV_QUEUE_TABLE"), "DynamoDB table name for pull queue")
	maxLeases := fs.Int("max-leases", 4, "Maximum concurrent local govd leases before pausing claims")
	interval := fs.Duration("interval", 5*time.Second, "Queue poll interval")
	once := fs.Bool("once", false, "Run a single poll pass and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	sockPath := *sockFlag
	if sockPath == "" {
		var err error
		sockPath, err = config.DefaultSocketPath()
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "fleetd worker: %v\n", err)
			return 1
		}
	}

	var wq queue.WorkQueue
	if *table != "" {
		if *region == "" {
			*region = "us-east-1"
		}
		var err error
		wq, err = ddbqueue.New(ddbqueue.Config{Region: *region, TableName: *table})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "fleetd worker: %v\n", err)
			return 1
		}
	} else {
		wq = memqueue.New(time.Now)
	}

	ctrl, err := fleet.NewWorkerController(fleet.WorkerConfig{
		HostID: *hostFlag,
		Queue:  wq,
		Headroom: fleet.GovdHeadroomChecker{
			SocketPath:      sockPath,
			MaxActiveLeases: *maxLeases,
		},
		Execute: func(_ context.Context, lease *queue.TaskLease) queue.TaskOutcome {
			_, _ = fmt.Fprintf(stdout, "fleetd worker %s claimed task %s (%s)\n", *hostFlag, lease.Task.ID, lease.Task.Branch)
			return queue.TaskOutcome{Success: true, Branch: lease.Task.Branch, Summary: "completed"}
		},
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fleetd worker: %v\n", err)
		return 1
	}

	if *once {
		if _, err := ctrl.PollOnce(ctx); err != nil {
			_, _ = fmt.Fprintf(stderr, "fleetd worker: %v\n", err)
			return 1
		}
		return 0
	}

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		if _, err := ctrl.PollOnce(ctx); err != nil && ctx.Err() == nil {
			_, _ = fmt.Fprintf(stderr, "fleetd worker poll error: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return 0
		case <-ticker.C:
		}
	}
}

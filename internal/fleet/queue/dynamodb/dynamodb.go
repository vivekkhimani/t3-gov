// Package dynamodb implements Contract 5's WorkQueue backed by AWS DynamoDB using
// conditional writes for atomic, fenced lease claims and heartbeats.
package dynamodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/fleet/queue"
)

// CommandRunner abstracts AWS CLI execution for testability.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// Config configures the DynamoDB WorkQueue driver.
type Config struct {
	Region    string
	TableName string
	AWSBin    string
	Runner    CommandRunner
	Now       func() time.Time
}

// Queue implements queue.WorkQueue using DynamoDB conditional expressions.
type Queue struct {
	region string
	table  string
	awsBin string
	runner CommandRunner
	now    func() time.Time
}

// New creates a DynamoDB WorkQueue driver.
func New(cfg Config) (*Queue, error) {
	if strings.TrimSpace(cfg.Region) == "" || strings.TrimSpace(cfg.TableName) == "" {
		return nil, errors.New("dynamodb queue: region and table_name are required")
	}
	if strings.TrimSpace(cfg.AWSBin) == "" {
		cfg.AWSBin = "aws"
	}
	runner := cfg.Runner
	if runner == nil {
		runner = execRunner{}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Queue{
		region: strings.TrimSpace(cfg.Region),
		table:  strings.TrimSpace(cfg.TableName),
		awsBin: strings.TrimSpace(cfg.AWSBin),
		runner: runner,
		now:    nowFn,
	}, nil
}

// Enqueue writes a new task item with attribute_not_exists(task_id) conditional guard.
func (q *Queue) Enqueue(ctx context.Context, task queue.TaskSpec) (string, error) {
	if strings.TrimSpace(task.Repo) == "" {
		return "", errors.New("dynamodb queue: task repo is required")
	}
	if strings.TrimSpace(task.ID) == "" {
		task.ID = fmt.Sprintf("task-%d", q.now().UnixNano())
	}
	specJSON, err := json.Marshal(task)
	if err != nil {
		return "", fmt.Errorf("dynamodb enqueue encode: %w", err)
	}
	item, err := json.Marshal(map[string]map[string]string{
		"task_id":          {"S": task.ID},
		"status":           {"S": string(queue.StatusQueued)},
		"spec_json":        {"S": string(specJSON)},
		"attempt":          {"N": "0"},
		"lease_expires_at": {"N": "0"},
	})
	if err != nil {
		return "", err
	}
	_, err = q.runner.Run(ctx, q.awsBin,
		"dynamodb", "put-item",
		"--region", q.region,
		"--table-name", q.table,
		"--item", string(item),
		"--condition-expression", "attribute_not_exists(task_id)",
	)
	if err != nil {
		return "", fmt.Errorf("dynamodb enqueue: %w", err)
	}
	return task.ID, nil
}

// Claim scans for a queued or lease-expired task and atomically claims it via a
// conditional UpdateItem so two racing workers can never claim the same lease.
func (q *Queue) Claim(ctx context.Context, hostID string, ttl time.Duration) (*queue.TaskLease, error) {
	if strings.TrimSpace(hostID) == "" {
		return nil, errors.New("dynamodb queue: hostID is required")
	}
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	now := q.now()
	nowUnix := strconv.FormatInt(now.Unix(), 10)
	expUnix := strconv.FormatInt(now.Add(ttl).Unix(), 10)

	scanValues, _ := json.Marshal(map[string]map[string]string{
		":queued": {"S": string(queue.StatusQueued)},
		":leased": {"S": string(queue.StatusLeased)},
		":now":    {"N": nowUnix},
	})
	out, err := q.runner.Run(ctx, q.awsBin,
		"dynamodb", "scan",
		"--region", q.region,
		"--table-name", q.table,
		"--filter-expression", "#st = :queued OR (#st = :leased AND lease_expires_at <= :now)",
		"--expression-attribute-names", `{"#st":"status"}`,
		"--expression-attribute-values", string(scanValues),
		"--limit", "10",
		"--output", "json",
	)
	if err != nil {
		return nil, fmt.Errorf("dynamodb claim scan: %w", err)
	}

	var scanResp struct {
		Items []map[string]map[string]string `json:"Items"`
	}
	if err := json.Unmarshal(out, &scanResp); err != nil {
		return nil, fmt.Errorf("dynamodb claim decode: %w", err)
	}

	for _, item := range scanResp.Items {
		taskID := item["task_id"]["S"]
		var spec queue.TaskSpec
		if err := json.Unmarshal([]byte(item["spec_json"]["S"]), &spec); err != nil {
			continue
		}
		attempt, _ := strconv.Atoi(item["attempt"]["N"])
		nextAttempt := attempt + 1
		leaseID := fmt.Sprintf("%s|%d|%s", taskID, nextAttempt, hostID)

		keyJSON, _ := json.Marshal(map[string]map[string]string{"task_id": {"S": taskID}})
		updVals, _ := json.Marshal(map[string]map[string]string{
			":queued":  {"S": string(queue.StatusQueued)},
			":leased":  {"S": string(queue.StatusLeased)},
			":now":     {"N": nowUnix},
			":exp":     {"N": expUnix},
			":host":    {"S": hostID},
			":lease":   {"S": leaseID},
			":attempt": {"N": strconv.Itoa(nextAttempt)},
		})
		_, updErr := q.runner.Run(ctx, q.awsBin,
			"dynamodb", "update-item",
			"--region", q.region,
			"--table-name", q.table,
			"--key", string(keyJSON),
			"--update-expression", "SET #st = :leased, host_id = :host, lease_id = :lease, lease_expires_at = :exp, attempt = :attempt",
			"--condition-expression", "#st = :queued OR (#st = :leased AND lease_expires_at <= :now)",
			"--expression-attribute-names", `{"#st":"status"}`,
			"--expression-attribute-values", string(updVals),
		)
		if updErr != nil {
			// Another worker won the conditional write; try the next candidate.
			if strings.Contains(updErr.Error(), "ConditionalCheckFailedException") {
				continue
			}
			return nil, fmt.Errorf("dynamodb claim update: %w", updErr)
		}
		return &queue.TaskLease{
			LeaseID:   leaseID,
			Task:      spec,
			HostID:    hostID,
			Attempt:   nextAttempt,
			ClaimedAt: now,
			ExpiresAt: now.Add(ttl),
		}, nil
	}
	return nil, nil
}

// Heartbeat extends lease_expires_at conditioned on lease_id still matching.
func (q *Queue) Heartbeat(ctx context.Context, leaseID string, ttl time.Duration) error {
	taskID, err := taskIDFromLease(leaseID)
	if err != nil {
		return err
	}
	if ttl <= 0 {
		ttl = 90 * time.Second
	}
	now := q.now()
	keyJSON, _ := json.Marshal(map[string]map[string]string{"task_id": {"S": taskID}})
	vals, _ := json.Marshal(map[string]map[string]string{
		":leased": {"S": string(queue.StatusLeased)},
		":lease":  {"S": leaseID},
		":now":    {"N": strconv.FormatInt(now.Unix(), 10)},
		":exp":    {"N": strconv.FormatInt(now.Add(ttl).Unix(), 10)},
	})
	_, err = q.runner.Run(ctx, q.awsBin,
		"dynamodb", "update-item",
		"--region", q.region,
		"--table-name", q.table,
		"--key", string(keyJSON),
		"--update-expression", "SET lease_expires_at = :exp",
		"--condition-expression", "#st = :leased AND lease_id = :lease AND lease_expires_at > :now",
		"--expression-attribute-names", `{"#st":"status"}`,
		"--expression-attribute-values", string(vals),
	)
	if err != nil {
		if strings.Contains(err.Error(), "ConditionalCheckFailedException") {
			return queue.ErrLeaseLost
		}
		return fmt.Errorf("dynamodb heartbeat: %w", err)
	}
	return nil
}

// Complete finalizes the task outcome conditioned on lease_id still being active.
func (q *Queue) Complete(ctx context.Context, leaseID string, outcome queue.TaskOutcome) error {
	taskID, err := taskIDFromLease(leaseID)
	if err != nil {
		return err
	}
	finalStatus := queue.StatusFailed
	if outcome.Success {
		finalStatus = queue.StatusSucceeded
	}
	outJSON, err := json.Marshal(outcome)
	if err != nil {
		return err
	}
	keyJSON, _ := json.Marshal(map[string]map[string]string{"task_id": {"S": taskID}})
	vals, _ := json.Marshal(map[string]map[string]string{
		":leased":  {"S": string(queue.StatusLeased)},
		":lease":   {"S": leaseID},
		":final":   {"S": string(finalStatus)},
		":outcome": {"S": string(outJSON)},
	})
	_, err = q.runner.Run(ctx, q.awsBin,
		"dynamodb", "update-item",
		"--region", q.region,
		"--table-name", q.table,
		"--key", string(keyJSON),
		"--update-expression", "SET #st = :final, outcome_json = :outcome",
		"--condition-expression", "#st = :leased AND lease_id = :lease",
		"--expression-attribute-names", `{"#st":"status"}`,
		"--expression-attribute-values", string(vals),
	)
	if err != nil {
		if strings.Contains(err.Error(), "ConditionalCheckFailedException") {
			return queue.ErrLeaseLost
		}
		return fmt.Errorf("dynamodb complete: %w", err)
	}
	return nil
}

// PendingCount implements queue.DepthInspector using DynamoDB Scan --select COUNT.
func (q *Queue) PendingCount(ctx context.Context) (int, error) {
	nowUnix := strconv.FormatInt(q.now().Unix(), 10)
	vals, _ := json.Marshal(map[string]map[string]string{
		":queued": {"S": string(queue.StatusQueued)},
		":leased": {"S": string(queue.StatusLeased)},
		":now":    {"N": nowUnix},
	})
	out, err := q.runner.Run(ctx, q.awsBin,
		"dynamodb", "scan",
		"--region", q.region,
		"--table-name", q.table,
		"--select", "COUNT",
		"--filter-expression", "#st = :queued OR (#st = :leased AND lease_expires_at <= :now)",
		"--expression-attribute-names", `{"#st":"status"}`,
		"--expression-attribute-values", string(vals),
		"--output", "json",
	)
	if err != nil {
		return 0, fmt.Errorf("dynamodb pending count: %w", err)
	}
	var resp struct {
		Count int `json:"Count"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return 0, fmt.Errorf("dynamodb pending count decode: %w", err)
	}
	return resp.Count, nil
}

func taskIDFromLease(leaseID string) (string, error) {
	parts := strings.SplitN(leaseID, "|", 3)
	if len(parts) != 3 || strings.TrimSpace(parts[0]) == "" {
		return "", queue.ErrLeaseLost
	}
	return parts[0], nil
}

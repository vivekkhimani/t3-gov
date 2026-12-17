// Package aws implements Contract 4's HostProvider for AWS EC2 worker fleets.
//
// It invokes the AWS CLI (or an injected Runner in tests) with explicit arguments
// and JSON parsing, keeping fleetd free of heavy SDK transitive bloat while
// inheriting standard AWS profiles, IMDSv2 roles, and STS credentials.
package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/vivekkhimani/t3-gov/internal/fleet/hostprovider"
)

// CommandRunner abstracts executing `aws` CLI commands for testability.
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

// Config configures the AWS EC2 HostProvider.
type Config struct {
	Region           string
	ProjectTag       string // defaults to "t3-gov"
	RoleTag          string // defaults to "t3-worker"
	DefaultSlotCount int    // defaults to 4
	AWSBin           string // defaults to "aws"
	Runner           CommandRunner
}

// EC2Provider manages fixed-size ARM64 t3-gov worker instances in AWS EC2.
type EC2Provider struct {
	region       string
	projectTag   string
	roleTag      string
	defaultSlots int
	awsBin       string
	runner       CommandRunner
}

// NewEC2Provider creates an AWS EC2 HostProvider.
func NewEC2Provider(cfg Config) (*EC2Provider, error) {
	if strings.TrimSpace(cfg.Region) == "" {
		return nil, errors.New("aws ec2 provider: region is required")
	}
	if strings.TrimSpace(cfg.ProjectTag) == "" {
		cfg.ProjectTag = "t3-gov"
	}
	if strings.TrimSpace(cfg.RoleTag) == "" {
		cfg.RoleTag = "t3-worker"
	}
	if cfg.DefaultSlotCount <= 0 {
		cfg.DefaultSlotCount = 4
	}
	if strings.TrimSpace(cfg.AWSBin) == "" {
		cfg.AWSBin = "aws"
	}
	runner := cfg.Runner
	if runner == nil {
		runner = execRunner{}
	}
	return &EC2Provider{
		region:       strings.TrimSpace(cfg.Region),
		projectTag:   strings.TrimSpace(cfg.ProjectTag),
		roleTag:      strings.TrimSpace(cfg.RoleTag),
		defaultSlots: cfg.DefaultSlotCount,
		awsBin:       strings.TrimSpace(cfg.AWSBin),
		runner:       runner,
	}, nil
}

// List describes all non-terminated EC2 worker instances matching Project/Role tags.
func (p *EC2Provider) List(ctx context.Context) ([]hostprovider.Host, error) {
	out, err := p.runner.Run(ctx, p.awsBin,
		"ec2", "describe-instances",
		"--region", p.region,
		"--filters",
		"Name=tag:Project,Values="+p.projectTag,
		"Name=tag:Role,Values="+p.roleTag,
		"Name=instance-state-name,Values=pending,running,stopping,stopped",
		"--output", "json",
	)
	if err != nil {
		return nil, fmt.Errorf("ec2 list: %w", err)
	}

	var resp struct {
		Reservations []struct {
			Instances []struct {
				InstanceID   string `json:"InstanceId"`
				InstanceType string `json:"InstanceType"`
				LaunchTime   string `json:"LaunchTime"`
				State        struct {
					Name string `json:"Name"`
				} `json:"State"`
				Tags []struct {
					Key   string `json:"Key"`
					Value string `json:"Value"`
				} `json:"Tags"`
			} `json:"Instances"`
		} `json:"Reservations"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("ec2 list decode: %w", err)
	}

	hosts := make([]hostprovider.Host, 0)
	for _, res := range resp.Reservations {
		for _, inst := range res.Instances {
			tags := make(map[string]string, len(inst.Tags))
			for _, t := range inst.Tags {
				tags[t.Key] = t.Value
			}
			slots := p.defaultSlots
			if raw, ok := tags["SlotsTotal"]; ok {
				if parsed, convErr := strconv.Atoi(raw); convErr == nil && parsed > 0 {
					slots = parsed
				}
			}
			lastActive, _ := time.Parse(time.RFC3339, inst.LaunchTime)
			hosts = append(hosts, hostprovider.Host{
				ID:           inst.InstanceID,
				Name:         tags["Name"],
				State:        hostprovider.HostState(inst.State.Name),
				InstanceType: inst.InstanceType,
				TailscaleDNS: tags["TailscaleDNS"],
				SlotsTotal:   slots,
				LastActiveAt: lastActive,
				Tags:         tags,
			})
		}
	}
	return hosts, nil
}

// Start wakes a stopped warm-standby EC2 worker instance.
func (p *EC2Provider) Start(ctx context.Context, hostID string) error {
	if strings.TrimSpace(hostID) == "" {
		return errors.New("ec2 start: hostID is required")
	}
	_, err := p.runner.Run(ctx, p.awsBin,
		"ec2", "start-instances",
		"--region", p.region,
		"--instance-ids", hostID,
		"--output", "json",
	)
	if err != nil {
		return fmt.Errorf("ec2 start %s: %w", hostID, err)
	}
	return nil
}

// Stop stops an idle EC2 worker instance ($0 compute burn while preserving EBS caches).
func (p *EC2Provider) Stop(ctx context.Context, hostID string) error {
	if strings.TrimSpace(hostID) == "" {
		return errors.New("ec2 stop: hostID is required")
	}
	_, err := p.runner.Run(ctx, p.awsBin,
		"ec2", "stop-instances",
		"--region", p.region,
		"--instance-ids", hostID,
		"--output", "json",
	)
	if err != nil {
		return fmt.Errorf("ec2 stop %s: %w", hostID, err)
	}
	return nil
}

// Spawn launches a new worker instance from the Golden AMI with IMDSv2 hop-limit=1.
func (p *EC2Provider) Spawn(ctx context.Context, spec hostprovider.HostSpec) (hostprovider.Host, error) {
	if strings.TrimSpace(spec.AMIID) == "" || strings.TrimSpace(spec.SubnetID) == "" {
		return hostprovider.Host{}, errors.New("ec2 spawn: ami_id and subnet_id are required")
	}
	if strings.TrimSpace(spec.InstanceType) == "" {
		spec.InstanceType = "m8g.4xlarge"
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = "t3gov-worker"
	}
	tagSpec := fmt.Sprintf("ResourceType=instance,Tags=[{Key=Name,Value=%s},{Key=Project,Value=%s},{Key=Role,Value=%s}]",
		name, p.projectTag, p.roleTag)

	args := []string{
		"ec2", "run-instances",
		"--region", p.region,
		"--image-id", spec.AMIID,
		"--instance-type", spec.InstanceType,
		"--subnet-id", spec.SubnetID,
		"--metadata-options", "HttpEndpoint=enabled,HttpTokens=required,HttpPutResponseHopLimit=1",
		"--tag-specifications", tagSpec,
		"--output", "json",
	}
	if spec.SecurityGroupID != "" {
		args = append(args, "--security-group-ids", spec.SecurityGroupID)
	}
	if spec.InstanceProfile != "" {
		args = append(args, "--iam-instance-profile", "Name="+spec.InstanceProfile)
	}

	out, err := p.runner.Run(ctx, p.awsBin, args...)
	if err != nil {
		return hostprovider.Host{}, fmt.Errorf("ec2 spawn: %w", err)
	}

	var resp struct {
		Instances []struct {
			InstanceID   string `json:"InstanceId"`
			InstanceType string `json:"InstanceType"`
		} `json:"Instances"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return hostprovider.Host{}, fmt.Errorf("ec2 spawn decode: %w", err)
	}
	if len(resp.Instances) == 0 {
		return hostprovider.Host{}, errors.New("ec2 spawn: no instances returned")
	}

	slots := spec.SlotsTotal
	if slots <= 0 {
		slots = p.defaultSlots
	}
	return hostprovider.Host{
		ID:           resp.Instances[0].InstanceID,
		Name:         name,
		State:        hostprovider.StatePending,
		InstanceType: resp.Instances[0].InstanceType,
		SlotsTotal:   slots,
		LastActiveAt: time.Now(),
	}, nil
}

// Terminate destroys an EC2 worker instance.
func (p *EC2Provider) Terminate(ctx context.Context, hostID string) error {
	if strings.TrimSpace(hostID) == "" {
		return errors.New("ec2 terminate: hostID is required")
	}
	_, err := p.runner.Run(ctx, p.awsBin,
		"ec2", "terminate-instances",
		"--region", p.region,
		"--instance-ids", hostID,
		"--output", "json",
	)
	if err != nil {
		return fmt.Errorf("ec2 terminate %s: %w", hostID, err)
	}
	return nil
}

package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/AR-IMMS/fleet-manager/cmd/fleet-sim/internal/profile"
	"github.com/google/uuid"
)

const rackUCapacity = 42

// CoreHTTPBootstrapper creates (or binds explicit) Core Asset Topology nodes,
// requests invitations via Core REST API, and exchanges them via Fleet HTTP.
type CoreHTTPBootstrapper struct {
	coreURL      string
	coreToken    string
	fleetHTTPURL string
	coreClient   *http.Client
	fleetClient  *http.Client
	runID        string

	mu       sync.Mutex
	roomID   string
	rackIDs  []string
	nextSlot int
}

// NewCoreHTTPBootstrapper constructs a Core REST + Fleet HTTP bootstrapper.
func NewCoreHTTPBootstrapper(
	coreURL string,
	coreToken string,
	fleetHTTPURL string,
	coreClient *http.Client,
	fleetClient *http.Client,
) (*CoreHTTPBootstrapper, error) {
	if strings.TrimSpace(coreURL) == "" {
		return nil, fmt.Errorf("core URL is required for core bootstrap mode")
	}
	if strings.TrimSpace(coreToken) == "" {
		return nil, fmt.Errorf("core bearer token is required for core bootstrap mode (--core-token or FLEET_SIM_CORE_TOKEN)")
	}
	if strings.TrimSpace(fleetHTTPURL) == "" {
		return nil, fmt.Errorf("fleet HTTP URL is required")
	}
	if coreClient == nil {
		coreClient = http.DefaultClient
	}
	if fleetClient == nil {
		fleetClient = http.DefaultClient
	}
	return &CoreHTTPBootstrapper{
		coreURL:      strings.TrimRight(coreURL, "/"),
		coreToken:    strings.TrimSpace(coreToken),
		fleetHTTPURL: strings.TrimRight(fleetHTTPURL, "/"),
		coreClient:   coreClient,
		fleetClient:  fleetClient,
		runID:        uuid.NewString()[:8],
	}, nil
}

// BootstrapNode ensures a valid Core Node (creating one under sim-rack if
// explicitNodeID is empty), requests an invitation, and exchanges it with Fleet.
func (b *CoreHTTPBootstrapper) BootstrapNode(ctx context.Context, p profile.AgentProfile, explicitNodeID string) (EnrolledNode, error) {
	nodeID := strings.TrimSpace(explicitNodeID)
	if nodeID == "" {
		var err error
		nodeID, err = b.createPlacedNode(ctx, p)
		if err != nil {
			return EnrolledNode{}, err
		}
	}

	inviteBody, err := b.doCoreJSON(ctx, http.MethodPost, "/api/v1/fleet/invitations", map[string]any{
		"node_id": nodeID,
	}, map[string]string{
		"Idempotency-Key": uuid.NewString(),
	}, http.StatusCreated)
	if err != nil {
		return EnrolledNode{}, fmt.Errorf("request Core fleet invitation for node %s: %w", nodeID, err)
	}

	invitationID, _ := inviteBody["invitation_id"].(string)
	invitationToken, _ := inviteBody["invitation_token"].(string)
	if invitationToken == "" {
		return EnrolledNode{}, fmt.Errorf("core invitation response for node %s missing invitation_token", nodeID)
	}

	agentID := uuid.NewString()
	exchanged, err := ExchangeInvitation(ctx, b.fleetClient, b.fleetHTTPURL, agentID, invitationToken)
	if err != nil {
		return EnrolledNode{}, fmt.Errorf("exchange Fleet invitation for node %s: %w", nodeID, err)
	}

	associationID := ""
	if invitationID != "" {
		associationID = "fleet:" + invitationID
	}

	node := EnrolledNode{
		AgentID:           exchanged.AgentID,
		NodeID:            exchanged.NodeID,
		InvitationID:      invitationID,
		AssociationID:     associationID,
		OpAMPCredentialID: exchanged.CredentialID,
		OpAMPToken:        exchanged.Credential,
		OpAMPEndpoint:     exchanged.OpAMPEndpoint,
		Profile:           p,
	}
	if exchanged.OTLPCredential != nil {
		node.OTLPCredentialID = exchanged.OTLPCredential.ID
		node.OTLPToken = exchanged.OTLPCredential.Token
	}
	return node, nil
}

// CleanupNode unlinks the simulated Agent via Core's durable unlink endpoint.
func (b *CoreHTTPBootstrapper) CleanupNode(ctx context.Context, node EnrolledNode) error {
	associationID := node.AssociationID
	if associationID == "" && node.AgentID != "" {
		agentData, err := b.doCoreJSON(ctx, http.MethodGet, "/api/v1/fleet/agents/"+node.AgentID, nil, nil, http.StatusOK)
		if err == nil {
			if assoc, ok := agentData["asset_association"].(map[string]any); ok {
				if id, ok := assoc["asset_association_id"].(string); ok {
					associationID = id
				}
			}
		}
	}
	if associationID == "" {
		return nil
	}

	_, err := b.doCoreJSON(
		ctx,
		http.MethodPost,
		"/api/v1/fleet/asset-associations/"+associationID+"/unlink",
		nil,
		nil,
		http.StatusAccepted,
		http.StatusOK,
	)
	if err != nil {
		return fmt.Errorf("unlink association %s for agent %s: %w", associationID, node.AgentID, err)
	}
	return nil
}

// CreateRevision uploads an immutable Collector configuration YAML via Core REST
// and returns the created (or SHA-256 deduplicated) revision_id.
func (b *CoreHTTPBootstrapper) CreateRevision(ctx context.Context, rawYAML string, description string) (string, error) {
	if strings.TrimSpace(rawYAML) == "" {
		return "", fmt.Errorf("bootstrap config YAML must not be empty")
	}
	payload := map[string]any{
		"raw_yaml": rawYAML,
	}
	if strings.TrimSpace(description) != "" {
		payload["description"] = strings.TrimSpace(description)
	}
	resp, err := b.doCoreJSON(
		ctx,
		http.MethodPost,
		"/api/v1/fleet/revisions",
		payload,
		nil,
		http.StatusCreated,
		http.StatusOK,
	)
	if err != nil {
		return "", fmt.Errorf("create fleet revision: %w", err)
	}
	revisionID, _ := resp["revision_id"].(string)
	if strings.TrimSpace(revisionID) == "" {
		return "", fmt.Errorf("create fleet revision response missing revision_id")
	}
	return revisionID, nil
}

// CreateBulkDeployment triggers a Bulk Deployment targeting agentIDs via Core REST
// and returns the created deployment_id.
func (b *CoreHTTPBootstrapper) CreateBulkDeployment(ctx context.Context, revisionID string, agentIDs []string, forceOverride bool) (string, error) {
	rev := strings.TrimSpace(revisionID)
	if rev == "" {
		return "", fmt.Errorf("revision_id is required for bulk deployment")
	}
	if len(agentIDs) == 0 {
		return "", fmt.Errorf("target_agent_ids must not be empty for bulk deployment")
	}
	resp, err := b.doCoreJSON(
		ctx,
		http.MethodPost,
		"/api/v1/fleet/deployments",
		map[string]any{
			"revision_id":      rev,
			"target_agent_ids": agentIDs,
			"force_override":   forceOverride,
		},
		map[string]string{
			"Idempotency-Key": uuid.NewString(),
		},
		http.StatusAccepted,
		http.StatusCreated,
		http.StatusOK,
	)
	if err != nil {
		return "", fmt.Errorf("create fleet bulk deployment: %w", err)
	}
	deploymentID, _ := resp["deployment_id"].(string)
	if strings.TrimSpace(deploymentID) == "" {
		return "", fmt.Errorf("create fleet bulk deployment response missing deployment_id")
	}
	return deploymentID, nil
}

func (b *CoreHTTPBootstrapper) createPlacedNode(ctx context.Context, p profile.AgentProfile) (string, error) {
	rackID, uPos, err := b.allocateRackSlot(ctx)
	if err != nil {
		return "", err
	}
	assetName := fmt.Sprintf("%s-%s", p.Hostname, b.runID)
	asset, err := b.doCoreJSON(ctx, http.MethodPost, "/api/v1/asset-topology/assets", map[string]any{
		"name":       assetName,
		"asset_type": "NODE",
	}, nil, http.StatusCreated)
	if err != nil {
		return "", fmt.Errorf("create simulated asset %s: %w", assetName, err)
	}
	nodeID, _ := asset["id"].(string)
	if nodeID == "" {
		return "", fmt.Errorf("created asset %s missing id", assetName)
	}

	if _, err := b.doCoreJSON(ctx, http.MethodPost, "/api/v1/asset-topology/assets/"+nodeID+"/placement", map[string]any{
		"rack_id":    rackID,
		"u_position": uPos,
	}, nil, http.StatusCreated, http.StatusOK); err != nil {
		return "", fmt.Errorf("place asset %s on rack %s U%d: %w", nodeID, rackID, uPos, err)
	}
	return nodeID, nil
}

func (b *CoreHTTPBootstrapper) allocateRackSlot(ctx context.Context) (string, int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.roomID == "" {
		dc, err := b.doCoreJSON(ctx, http.MethodGet, "/api/v1/asset-topology/data-centers/default", nil, nil, http.StatusOK)
		if err != nil {
			return "", 0, fmt.Errorf("get default data center: %w", err)
		}
		dcID, _ := dc["id"].(string)
		if dcID == "" {
			return "", 0, fmt.Errorf("default data center missing id")
		}
		site, err := b.doCoreJSON(ctx, http.MethodPost, "/api/v1/asset-topology/data-centers/"+dcID+"/sites", map[string]any{
			"name": "sim-site-" + b.runID,
		}, nil, http.StatusCreated)
		if err != nil {
			return "", 0, fmt.Errorf("create sim site: %w", err)
		}
		siteID, _ := site["id"].(string)
		room, err := b.doCoreJSON(ctx, http.MethodPost, "/api/v1/asset-topology/sites/"+siteID+"/rooms", map[string]any{
			"name":         "sim-room-" + b.runID,
			"width_mm":     100000,
			"depth_mm":     20000,
			"grid_snap_mm": 1000,
		}, nil, http.StatusCreated)
		if err != nil {
			return "", 0, fmt.Errorf("create sim room: %w", err)
		}
		roomID, _ := room["id"].(string)
		if roomID == "" {
			return "", 0, fmt.Errorf("created sim room missing id")
		}
		b.roomID = roomID
	}

	rackIdx := b.nextSlot / rackUCapacity
	uPos := (b.nextSlot % rackUCapacity) + 1
	for len(b.rackIDs) <= rackIdx {
		roomMap, err := b.doCoreJSON(ctx, http.MethodGet, "/api/v1/asset-topology/rooms/"+b.roomID+"/map", nil, nil, http.StatusOK)
		if err != nil {
			return "", 0, fmt.Errorf("read room %s map: %w", b.roomID, err)
		}
		rev := "0"
		if revNum, ok := roomMap["layout_revision"].(float64); ok {
			rev = fmt.Sprintf("%.0f", revNum)
		}
		nextIdx := len(b.rackIDs)
		rackName := "sim-rack"
		if nextIdx > 0 {
			rackName = fmt.Sprintf("sim-rack-%d", nextIdx+1)
		}
		rack, err := b.doCoreJSON(ctx, http.MethodPost, "/api/v1/asset-topology/rooms/"+b.roomID+"/racks", map[string]any{
			"name":       rackName + "-" + b.runID,
			"column":     nextIdx * 2,
			"row":        0,
			"rotation":   0,
			"u_capacity": rackUCapacity,
		}, map[string]string{
			"If-Match": fmt.Sprintf("%q", rev),
		}, http.StatusCreated)
		if err != nil {
			return "", 0, fmt.Errorf("create %s: %w", rackName, err)
		}
		rackID, _ := rack["id"].(string)
		if rackID == "" {
			return "", 0, fmt.Errorf("created %s missing id", rackName)
		}
		b.rackIDs = append(b.rackIDs, rackID)
	}
	b.nextSlot++
	return b.rackIDs[rackIdx], uPos, nil
}

func (b *CoreHTTPBootstrapper) doCoreJSON(
	ctx context.Context,
	method string,
	path string,
	body any,
	extraHeaders map[string]string,
	expectedStatuses ...int,
) (map[string]any, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, b.coreURL+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("build request %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+b.coreToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := b.coreClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read %s %s response: %w", method, path, err)
	}

	matched := false
	for _, code := range expectedStatuses {
		if resp.StatusCode == code {
			matched = true
			break
		}
	}
	if !matched {
		return nil, fmt.Errorf("%s %s returned %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	if len(bytes.TrimSpace(respBytes)) == 0 {
		return map[string]any{}, nil
	}
	var envelope map[string]any
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		return nil, fmt.Errorf("decode %s %s response: %w", method, path, err)
	}
	if inner, ok := envelope["data"].(map[string]any); ok {
		return inner, nil
	}
	return envelope, nil
}

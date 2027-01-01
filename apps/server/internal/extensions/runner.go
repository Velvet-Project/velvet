package extensions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

const (
	maximumBrokerContinuations   = 16
	maximumHTTPContinuationState = 64 << 10
)

type Request struct {
	Version      string          `json:"version"`
	RequestID    string          `json:"requestId"`
	Kind         string          `json:"kind"`
	Name         string          `json:"name"`
	Method       string          `json:"method,omitempty"`
	Actor        *Actor          `json:"actor,omitempty"`
	Payload      json.RawMessage `json:"payload"`
	BrokerResult *BrokerResult   `json:"brokerResult,omitempty"`
	// BrokerResults answers a protocol round's batched broker calls, in
	// the order the round asked them.
	BrokerResults []BrokerResult   `json:"brokerResults,omitempty"`
	Host          HostCapabilities `json:"host"`

	// options carries host-only invocation settings. It is never serialized
	// to the extension or into a durable invocation journal.
	options      *invocationOptions
	documents    *documentScope
	userDataCall *userdata.Call // Only the internal user-data host waits for admission.
	// eventTrace is host-only; the journal persists it separately from guest input.
	eventTrace []string
	// published, when set, runs once an acknowledged invocation's owned data
	// is published, still under the workspace lock, so what it records lands
	// in the same hold as the data (a migration's ledger entry). Its error
	// fails the invocation.
	published func() error
}

// invocationOptions narrows one invocation's HTTP broker use. Core sets them
// for a host contract that binds a credential it holds (never visible to the
// extension) or caps the request budget below the manifest limit.
type invocationOptions struct {
	credentials      extensionbroker.CredentialStore
	maxRequests      int
	maxResponseBytes int64
	providerHosts    []extensionbroker.ProviderHost
	providerBaseURL  string
	// providerBaseURLLocal applies the local-network rules to providerBaseURL.
	providerBaseURLLocal bool
	httpRequests         int
	throttle             MetadataProviderThrottle
}

// Actor is the narrow caller identity exposed to an extension. ID is stable
// only within one extension; raw identity-provider claims never enter WASI.
type Actor struct {
	AccountID string `json:"accountId,omitempty"`
	ID        string `json:"id"`
	Role      string `json:"role"`
}

type Response struct {
	Version       string          `json:"version"`
	RequestID     string          `json:"requestId"`
	OK            bool            `json:"ok"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	Error         string          `json:"error,omitempty"`
	BrokerRequest *BrokerRequest  `json:"brokerRequest,omitempty"`
	// BrokerRequests is a protocol round's batch of broker calls.
	BrokerRequests []BrokerRequest `json:"brokerRequests,omitempty"`
}

type BrokerRequest struct {
	RequestID        string            `json:"requestId"`
	Capability       BrokerCapability  `json:"capability,omitempty"`
	Operation        string            `json:"operation,omitempty"`
	Payload          json.RawMessage   `json:"payload,omitempty"`
	Method           string            `json:"method"`
	URL              string            `json:"url"`
	Headers          map[string]string `json:"headers,omitempty"`
	Body             []byte            `json:"body,omitempty"`
	CredentialHandle string            `json:"credentialHandle,omitempty"`
	// State is guest-supplied data carried to the next HTTP continuation without going upstream.
	State json.RawMessage `json:"state,omitempty"`
}

type BrokerResult struct {
	RequestID  string              `json:"requestId"`
	Payload    json.RawMessage     `json:"payload,omitempty"`
	StatusCode int                 `json:"statusCode,omitempty"`
	Headers    map[string][]string `json:"headers,omitempty"`
	State      json.RawMessage     `json:"state,omitempty"`
	Body       []byte              `json:"body,omitempty"`
	Error      string              `json:"error,omitempty"`
}

type Runner struct {
	registry         *Registry
	mu               sync.Mutex
	active           map[string]int
	userDataQueue    []*userDataWaiter
	continuePromoted bool
}

func NewRunner(registry *Registry) *Runner {
	if registry == nil {
		return &Runner{}
	}
	return registry.sharedRunner()
}

func (runner *Runner) Invoke(ctx context.Context, id, credential string, permission Permission,
	request Request) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err // Or the credential would be called invalid.
	}
	credentialValid := runner != nil && runner.registry != nil &&
		runner.registry.VerifyCredential(ctx, id, credential, permission)
	if request.Kind == "migration" && runner != nil && runner.registry != nil {
		credentialValid = runner.registry.verifyCredentialForState(id, credential, permission, StateMigrating)
	}
	if runner == nil || runner.registry == nil || request.Version != ContractVersion || request.RequestID == "" ||
		!identifierPattern.MatchString(request.Kind) || !requestNameValid(request.Kind, request.Name) ||
		!json.Valid(request.Payload) || len(request.Payload) > 1<<20 ||
		!credentialValid {
		return Response{}, ErrInvalid
	}
	items, err := runner.registry.List(ctx)
	if err != nil {
		return Response{}, err
	}
	index := findInstallation(items, id)
	expectedState := StateEnabled
	if request.Kind == "migration" {
		expectedState = StateMigrating
	}
	if index < 0 || items[index].State != expectedState || items[index].Manifest.Distribution == DistributionClientPlugin {
		return Response{}, ErrNotFound
	}
	item := items[index]
	credentialDigest := sha256.Sum256([]byte(credential))
	if item.CredentialDigest != hex.EncodeToString(credentialDigest[:]) || !permissionsSubset([]Permission{permission}, item.GrantedPermissions) {
		return Response{}, ErrInvalid
	}
	request.eventTrace = EventTrace(ctx)
	request.Host = runner.registry.hostCapabilitiesSnapshot()
	timeout := time.Duration(item.Manifest.Limits.TimeoutSeconds) * time.Second
	module := filepath.Join(runner.registry.extensionRoot(id), "package", item.Digest, item.Manifest.Executable)
	// Before the plugin's place and any lock are taken, so that it can be updated or disabled meanwhile, and its next version runs.
	compileContext, stopWaiting := context.WithTimeout(ctx, timeout)
	err = runner.registry.compiler.wait(compileContext, item.Manifest, module, runner.registry.compilationCacheDir(),
		func() bool { return runner.invocationCurrent(compileContext, item, expectedState) })
	stopWaiting()
	if err != nil {
		return Response{}, err
	}
	if id == UserDataPluginID && request.userDataCall != nil {
		if err := runner.admitUserData(ctx, item.Manifest.Limits.MaxConcurrentTasks, *request.userDataCall); err != nil {
			return Response{}, err
		}
	} else if !runner.admit(id, item.Manifest.Limits.MaxConcurrentTasks) {
		return Response{}, ErrConflict
	}
	defer runner.release(id)
	if invocationAdmitted != nil {
		invocationAdmitted(id, request.RequestID)
	}
	timeoutContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	persistsOwnedData := permissionsSubset([]Permission{PermissionUserData}, item.GrantedPermissions) ||
		(request.Kind == "resource" && permission == PermissionResourcesWrite) ||
		((request.Kind == "task" || request.Kind == "migration") && permission == PermissionTasksRun)
	workspaceLock := runner.registry.workspaceLock(id)
	if err := lockContext(timeoutContext, workspaceLock); err != nil {
		return Response{}, err
	}
	if !runner.invocationCurrent(timeoutContext, item, expectedState) {
		workspaceLock.Unlock()
		return Response{}, ErrInvalid
	}
	// While a restore of the user-data plugin's data waits for its clear
	// generations to be advanced, only that advance, the plugin's migrations
	// and Core's legacy handoff run; checked under the workspace lock, so a
	// call admitted before the restore published cannot slip past it.
	if id == UserDataPluginID && request.Kind != "migration" &&
		!(request.Kind == "task" && request.Name == userdata.ClearGenerationsTask) &&
		ctx.Value(restoreGateExempt{}) == nil && runner.registry.restorePending(id) {
		workspaceLock.Unlock()
		return Response{}, errUserDataRestorePending
	}
	if id == UserDataPluginID && runner.registry.privacy != nil {
		if err := runner.registry.admitPrivateCall(ctx, item, request); err != nil {
			workspaceLock.Unlock()
			return Response{}, err
		}
	}
	// Without a storage key, browser-only setup can still run the
	// idempotent directory migration in a disposable, empty workspace.
	if id == UserDataPluginID && runner.registry.privacy != nil && len(runner.registry.privacy.records) == 0 {
		persistsOwnedData = false
	}
	directWorkspace := id == peopleIdentificationExtensionID && persistsOwnedData
	if directWorkspace {
		if err := runner.recoverDurableInvocation(timeoutContext, item, expectedState); err != nil {
			workspaceLock.Unlock()
			return Response{}, err
		}
	}
	if err := runner.registry.recoverInvocationData(timeoutContext, item); err != nil {
		workspaceLock.Unlock()
		return Response{}, err
	}
	// Keep the lock through the entire read so the mounted directory stays stable.
	readOnly := id == UserDataPluginID && persistsOwnedData && runner.registry.readOnlyRail(request.userDataCall, request.Actor)
	workspace, err := runner.registry.prepareWorkspace(timeoutContext, item, persistsOwnedData, readOnly)
	if err != nil {
		workspaceLock.Unlock()
		return Response{}, err
	}
	if persistsOwnedData {
		defer workspaceLock.Unlock()
	} else {
		workspaceLock.Unlock()
	}
	if !directWorkspace && !readOnly {
		defer os.RemoveAll(workspace)
	}
	if id == UserDataPluginID && runner.registry.privacy != nil {
		request.documents, err = runner.registry.documentScope(workspace, item.Manifest, request)
		if err != nil {
			return Response{}, err
		}
	}
	var response Response
	seenBrokerRequests := make(map[string]struct{})
	var brokerInvocation *HTTPBrokerInvocation
	durableActive := false
	durableBrokerCommitted := false
	durableWorkspace := workspace
	if directWorkspace && persistsOwnedData {
		if err := runner.registry.writeDurableInvocation(item, expectedState, durableWorkspace,
			"module-pending", request, nil); err != nil {
			return Response{}, err
		}
		durableActive = true
	}
	for continuation := 0; ; continuation++ {
		if id == UserDataPluginID && (runner.registry.privacy != nil || (request.userDataCall != nil && request.Actor != nil && request.Kind == "resource")) {
			response, err = runner.registry.userDataWorker.run(timeoutContext, module, workspace, runner.registry.compilationCacheDir(), item.Manifest.Limits, request, readOnly)
		} else {
			response, err = runExtensionModule(timeoutContext, module, workspace, runner.registry.compilationCacheDir(), item.Manifest.Limits, request, readOnly)
		}
		if err != nil {
			return Response{}, err
		}
		if response.BrokerRequest == nil {
			break
		}
		if continuation >= maximumBrokerContinuations || response.OK || response.Payload != nil || response.Error != "" {
			return Response{}, errors.New("extension returned an invalid broker continuation")
		}
		if _, duplicate := seenBrokerRequests[response.BrokerRequest.RequestID]; duplicate {
			return Response{}, errors.New("extension repeated a broker request identifier")
		}
		seenBrokerRequests[response.BrokerRequest.RequestID] = struct{}{}
		if response.BrokerRequest.Capability != "" {
			if id == peopleIdentificationExtensionID && persistsOwnedData {
				if err := runner.registry.writeDurableInvocation(item, expectedState, durableWorkspace,
					"broker-pending", request, response.BrokerRequest); err != nil {
					return Response{}, err
				}
				durableActive = true
			}
			payload, brokerErr := runner.registry.runCapabilityBroker(timeoutContext, item, response.BrokerRequest)
			if errors.Is(brokerErr, context.Canceled) || errors.Is(brokerErr, context.DeadlineExceeded) {
				return Response{}, brokerErr
			}
			request.BrokerResult = &BrokerResult{RequestID: response.BrokerRequest.RequestID, Payload: payload}
			if brokerErr != nil {
				request.BrokerResult.Error = brokerErrorCode(brokerErr)
			}
			if durableActive {
				if err := runner.registry.writeDurableInvocation(item, expectedState, durableWorkspace,
					"resume", request, nil); err != nil {
					return Response{}, err
				}
				// A broker error is an acknowledged non-mutation, not a Core-side
				// commit that must pin the invocation journal forever. Successful
				// broker results remain roll-forward-only because they may already
				// have changed durable host state.
				durableBrokerCommitted = brokerErr == nil
			}
		} else {
			if len(response.BrokerRequest.State) > maximumHTTPContinuationState {
				return Response{}, errors.New("extension HTTP continuation state is too large")
			}
			if brokerInvocation == nil {
				brokerInvocation, err = runner.registry.beginHTTPBrokerInvocation(timeoutContext, item, request.options)
				if err != nil {
					return Response{}, ErrInvalid
				}
			}
			brokerResponse, brokerErr := brokerInvocation.Do(timeoutContext, extensionbroker.Request{
				RequestID: response.BrokerRequest.RequestID, Method: response.BrokerRequest.Method,
				URL: response.BrokerRequest.URL, Headers: response.BrokerRequest.Headers, Body: response.BrokerRequest.Body,
				CredentialHandle: response.BrokerRequest.CredentialHandle,
			})
			optionalPortrait := request.options != nil && isOptionalMetadataPortraitRequest(id, response.BrokerRequest, request.BrokerResult)
			if request.options != nil {
				request.options.httpRequests++
				if brokerErr == nil && !optionalPortrait {
					request.options.throttle.observe(brokerResponse)
				}
			}
			// If just the portrait HTTP request timed out, the extension can still return the profile.
			localPortraitTimeout := optionalPortrait && timeoutContext.Err() == nil
			if errors.Is(brokerErr, context.Canceled) ||
				(errors.Is(brokerErr, context.DeadlineExceeded) && !localPortraitTimeout) ||
				errors.Is(brokerErr, extensionbroker.ErrAuditUnavailable) {
				return Response{}, brokerErr
			}
			request.BrokerResult = brokerResult(response.BrokerRequest.RequestID, brokerResponse, brokerErr)
			request.BrokerResult.State = response.BrokerRequest.State
		}
	}
	if !runner.invocationCurrent(timeoutContext, item, expectedState) {
		return Response{}, ErrInvalid
	}
	if response.OK && persistsOwnedData && !readOnly {
		var err error
		if durableActive {
			err = runner.registry.finishDurableInvocation(item)
		} else if directWorkspace {
			err = nil
		} else {
			err = runner.registry.publishWorkspace(timeoutContext, item, workspace)
		}
		if err != nil {
			return Response{}, err
		}
		if request.published != nil {
			if err := request.published(); err != nil {
				return Response{}, err
			}
		}
	} else if durableActive && durableBrokerCommitted {
		// A broker may already have committed a Core-side mutation. Keep the
		// resume journal until the extension acknowledges that result so a
		// later invocation rolls forward instead of publishing one side only.
		return response, nil
	} else if durableActive {
		if err := runner.registry.finishDurableInvocation(item); err != nil {
			return Response{}, err
		}
	}
	return response, nil
}

func (runner *Runner) recoverDurableInvocation(ctx context.Context, item Installation, expectedState State) error {
	journal, exists, err := runner.registry.readDurableInvocation(item, expectedState)
	if err != nil || !exists {
		return err
	}
	ctx, err = WithEventTrace(ctx, journal.Trace)
	if err != nil {
		return err
	}
	journal.Request.eventTrace = EventTrace(ctx)
	workspaceRoot := filepath.Join(runner.registry.extensionRoot(item.Manifest.ID), "runtime", "workspaces")
	originalWorkspace := filepath.Join(workspaceRoot, journal.Workspace)
	dataWorkspace := filepath.Join(runner.registry.extensionRoot(item.Manifest.ID), "data")
	if journal.Workspace != "data" && journal.Phase == "broker-pending" {
		if _, statErr := os.Stat(originalWorkspace); statErr == nil {
			if err := runner.registry.stageDurableInvocation(ctx, item, originalWorkspace); err != nil {
				return err
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
	}
	request := journal.Request
	pending := journal.PendingBroker
	brokerCommitted := journal.Phase == "resume" && journal.Request.BrokerResult != nil &&
		journal.Request.BrokerResult.Error == ""
	module := filepath.Join(runner.registry.extensionRoot(item.Manifest.ID), "package", item.Digest, item.Manifest.Executable)
	seen := map[string]struct{}{}
	for continuation := 0; ; continuation++ {
		if pending != nil {
			if _, duplicate := seen[pending.RequestID]; duplicate || pending.Capability == "" {
				return ErrInvalid
			}
			seen[pending.RequestID] = struct{}{}
			payload, brokerErr := runner.registry.runCapabilityBroker(ctx, item, pending)
			if errors.Is(brokerErr, context.Canceled) || errors.Is(brokerErr, context.DeadlineExceeded) {
				return brokerErr
			}
			request.BrokerResult = &BrokerResult{RequestID: pending.RequestID, Payload: payload}
			if brokerErr != nil {
				request.BrokerResult.Error = brokerErrorCode(brokerErr)
			}
			if err := runner.registry.writeDurableInvocation(item, expectedState, originalWorkspace,
				"resume", request, nil); err != nil {
				return err
			}
			brokerCommitted = brokerErr == nil
			pending = nil
		}
		response, err := runExtensionModule(ctx, module, dataWorkspace, runner.registry.compilationCacheDir(), item.Manifest.Limits, request, false)
		if err != nil {
			return err
		}
		if response.BrokerRequest == nil {
			if !runner.invocationCurrent(ctx, item, expectedState) {
				return ErrInvalid
			}
			if response.OK {
				return runner.registry.finishDurableInvocation(item)
			}
			if brokerCommitted {
				return errors.New("durable extension invocation has not acknowledged its broker result")
			}
			return runner.registry.finishDurableInvocation(item)
		}
		if continuation >= maximumBrokerContinuations || response.OK || response.Payload != nil ||
			response.Error != "" || response.BrokerRequest.Capability == "" {
			return ErrInvalid
		}
		pending = response.BrokerRequest
		request.BrokerResult = nil
		if err := runner.registry.writeDurableInvocation(item, expectedState, originalWorkspace,
			"broker-pending", request, pending); err != nil {
			return err
		}
	}
}

func (runner *Runner) invocationCurrent(ctx context.Context, expected Installation, state State) bool {
	items, err := runner.registry.List(ctx)
	if err != nil {
		return false
	}
	index := findInstallation(items, expected.Manifest.ID)
	return index >= 0 && items[index].State == state && sameInvocationAuthority(items[index], expected)
}

func runExtensionModule(ctx context.Context, module, workspace, compilationCache string, limits Limits,
	request Request, readOnly bool) (Response, error) {
	worker, err := os.Executable()
	if err != nil {
		return Response{}, fmt.Errorf("resolve extension worker: %w", err)
	}
	// Every plugin's workers share one bound, waited for within the timeout.
	release, err := acquireWorker(ctx)
	if err != nil {
		return Response{}, err
	}
	defer release()
	maximumResponseBytes := limits.MaxResponseBytes
	workerLimits := workerLimitsFor(limits)
	workerLimits.ReadOnly = readOnly
	arguments := append([]string{"extension-worker"}, workerLimits.arguments()...)
	arguments = append(arguments, module, workspace)
	if compilationCache != "" {
		arguments = append(arguments, compilationCache)
	}
	command := exec.CommandContext(ctx, worker, arguments...)
	command.Dir = workspace
	command.Env = []string{}
	payload, _ := json.Marshal(request)
	command.Stdin = bytes.NewReader(append(payload, '\n'))
	var stdout, stderr bytes.Buffer
	command.Stdout = &limitWriter{writer: &stdout, remaining: maximumResponseBytes}
	command.Stderr = &limitWriter{writer: &stderr, remaining: 64 << 10}
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return Response{}, ctx.Err()
		}
		return Response{}, fmt.Errorf("extension process failed: %w", err)
	}
	return decodeWorkerResponse(stdout.Bytes(), request.RequestID)
}

func decodeWorkerResponse(payload []byte, requestID string) (Response, error) {
	var response Response
	if err := json.Unmarshal(payload, &response); err != nil || response.Version != ContractVersion ||
		response.RequestID != requestID || response.BrokerRequest == nil && !response.OK && strings.TrimSpace(response.Error) == "" ||
		(response.Payload != nil && !json.Valid(response.Payload)) {
		return Response{}, errors.New("extension returned an invalid response")
	}
	return response, nil
}

func brokerResult(requestID string, response extensionbroker.Response, err error) *BrokerResult {
	result := &BrokerResult{RequestID: requestID}
	if err == nil {
		result.StatusCode = response.StatusCode
		result.Headers = map[string][]string(response.Headers)
		result.Body = response.Body
		return result
	}
	switch {
	case errors.Is(err, context.Canceled):
		result.Error = "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		result.Error = "deadline_exceeded"
	case errors.Is(err, extensionbroker.ErrBudgetExhausted):
		result.Error = "budget_exhausted"
	case errors.Is(err, extensionbroker.ErrCredentialUnavailable):
		result.Error = "credential_unavailable"
	case errors.Is(err, extensionbroker.ErrResponseTooLarge):
		result.Error = "response_too_large"
	case errors.Is(err, extensionbroker.ErrAuditUnavailable):
		result.Error = "audit_unavailable"
	case errors.Is(err, extensionbroker.ErrDenied), errors.Is(err, ErrInvalid):
		result.Error = "denied"
	default:
		result.Error = "request_failed"
	}
	return result
}

func lockContext(ctx context.Context, lock *sync.Mutex) error {
	acquired := make(chan struct{}, 1)
	go func() {
		lock.Lock()
		acquired <- struct{}{}
	}()
	select {
	case <-ctx.Done():
		go func() {
			<-acquired
			lock.Unlock()
		}()
		return ctx.Err()
	case <-acquired:
		return nil
	}
}

func requestNameValid(kind, name string) bool {
	if kind == "route" {
		return validRoutes([]string{name})
	}
	return identifierPattern.MatchString(name)
}

// invocationAdmitted is a test seam run once an invocation of extension id
// holds one of its concurrency slots, so a test can act while it is held
// instead of waiting a while.
var invocationAdmitted func(id, requestID string)

func (runner *Runner) admit(id string, maximum int) bool {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if runner.active[id] >= maximum {
		return false
	}
	runner.active[id]++
	return true
}

func (runner *Runner) release(id string) {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	runner.active[id]--
	if id == UserDataPluginID {
		runner.wakeUserData()
	}
}

type limitWriter struct {
	writer    io.Writer
	remaining int64
}

func (writer *limitWriter) Write(payload []byte) (int, error) {
	if int64(len(payload)) > writer.remaining {
		return 0, errors.New("extension response exceeded its limit")
	}
	written, err := writer.writer.Write(payload)
	writer.remaining -= int64(written)
	return written, err
}

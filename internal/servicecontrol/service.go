package servicecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"fls-go/internal/operations"
)

var (
	ErrUnavailable    = errors.New("service control is unavailable")
	ErrBusy           = errors.New("another service control request is active")
	ErrInstanceChange = errors.New("service instance changed")
	ErrInvalid        = errors.New("invalid service control request")
	ErrRestart        = errors.New("service restart requested")
)

type Controller struct {
	operations *operations.Service
	instanceID string
	mode       string
	request    func(string)

	mu     sync.Mutex
	active bool
}

func New(receipts *operations.Service, instanceID, mode string, request func(string)) *Controller {
	return &Controller{operations: receipts, instanceID: instanceID, mode: mode, request: request}
}

func (c *Controller) Available() bool {
	return c != nil && c.operations != nil && c.mode != "" && c.request != nil
}

func (c *Controller) InstanceID() string {
	if c == nil {
		return ""
	}
	return c.instanceID
}

func (c *Controller) Mode() string {
	if c == nil {
		return ""
	}
	return c.mode
}

func (c *Controller) Submit(ctx context.Context, request operations.Request, action, expectedInstance string) (operations.Receipt, error) {
	if !c.Available() || !operations.ValidRequestID(request.RequestID) || !operations.ValidRequestID(request.Key) {
		return operations.Receipt{}, ErrUnavailable
	}
	if action != "stop" && action != "restart" || expectedInstance != c.instanceID {
		if expectedInstance != c.instanceID {
			return operations.Receipt{}, ErrInstanceChange
		}
		return operations.Receipt{}, ErrInvalid
	}
	c.mu.Lock()
	if c.active {
		c.mu.Unlock()
		return operations.Receipt{}, ErrBusy
	}
	c.active = true
	c.mu.Unlock()

	options, _ := json.Marshal(map[string]string{"action": action, "instance_id": expectedInstance, "mode": c.mode})
	request.Intent = operations.Intent{
		Kind: "service.control", ResourceType: "service", ResourceID: "local",
		Options: options,
	}
	claim, err := c.operations.Claim(ctx, request)
	if err != nil {
		c.mu.Lock()
		c.active = false
		c.mu.Unlock()
		return operations.Receipt{}, err
	}
	if claim.Owner {
		c.request(action)
	}
	c.mu.Lock()
	c.active = false
	c.mu.Unlock()
	return claim.Receipt, nil
}

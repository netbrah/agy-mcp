package manager

import "errors"

// Steer queues msg for a running job; the PreInvocation hook (internal/hookscripts/steer.sh)
// injects it before the agent's next model call. target "" = the job's root conversation,
// otherwise a conversation id (e.g. a swarm worker). Owned by piece "steer" (SPEC.md).
func (m *Manager) Steer(id, msg, target string) (SteerAck, error) {
	return SteerAck{}, errors.New("steer: not implemented")
}

// SteerAck reports where a steer message was queued.
type SteerAck struct {
	JobID     string `json:"job_id"`
	MessageID string `json:"message_id"`
	Target    string `json:"target,omitempty"`
	Path      string `json:"path"`
}

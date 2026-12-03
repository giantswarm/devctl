package circleciclient

import (
	"errors"
	"fmt"
)

// ErrFromStatuses is what a CircleCI opener answers when it holds no usable
// CircleCI token and the waits may judge CircleCI from the commit statuses
// its jobs post to GitHub instead, as with their CircleCIFromStatuses. A
// wait that gets it reads the jobs the configuration runs and their
// statuses, and warns with the error's words.
var ErrFromStatuses = errors.New("CircleCI is judged from the commit statuses its jobs post to GitHub")

// FromStatuses is ErrFromStatuses for cause, the reason no CircleCI token is
// usable.
func FromStatuses(cause error) error {
	return fmt.Errorf("%w, without a usable CircleCI token: %v", ErrFromStatuses, cause)
}

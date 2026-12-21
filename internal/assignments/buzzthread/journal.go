package buzzthread

import (
	"errors"

	bolt "go.etcd.io/bbolt"
)

var ErrBinding = errors.New("invalid or unknown Buzz thread binding")

// Binding pins one verified service root to the enrolled channel, participants,
// Personal Box, and original assignment. A root can only be bound once.
type Binding struct {
	RootID        string
	Channel       string
	ServicePubKey string
	HumanPubKey   string
	BoxID         string
	AssignmentID  string
}

// Event is the projection of a verified signed event. Root and Parent contain
// the corresponding thread tags, when present. Plain indicates ordinary text
// without extra tags. CreatedAt is Unix seconds and Milliseconds is 0–999.
type Event struct {
	ID           string
	PubKey       string
	Root         string
	Parent       string
	Content      string
	CreatedAt    int64
	Milliseconds int
	Plain        bool
}

// Claim is an archived batch of replies. Its ID is scoped to the binding.
type Claim struct {
	ID                    uint64
	Replies               []Event
	SuccessorAssignmentID string
}

// InFlight reads the last active claim preserved in an archived journal.
func (j *Journal) InFlight(binding Binding) (*Claim, error) {
	var claim *Claim
	err := storageError(j.db.View(func(tx *bolt.Tx) error {
		thread, err := loadThread(tx.Bucket(journalBucket), binding)
		if err == nil {
			claim = thread.Active
		}
		return err
	}))
	return claim, err
}

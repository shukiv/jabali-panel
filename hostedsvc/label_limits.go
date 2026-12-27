package hostedsvc

import (
	"errors"
	"time"
)

var ErrIPLabelCap = errors.New("hostedsvc: new label cap reached for this source address")

const (
	// Older certificates for a label have expired before its name can be issued again.
	labelReissueHold     = 90 * 24 * time.Hour
	newLabelsPerIP30Days = 4
	newLabelsIPWindow    = 30 * 24 * time.Hour
)

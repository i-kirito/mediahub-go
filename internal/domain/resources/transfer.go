package resources

import (
	"errors"
	"fmt"
)

var (
	ErrTransferNotStarted       = errors.New("115 转存请求尚未发送")
	ErrHDHiveInsufficientPoints = fmt.Errorf("影巢积分不足: %w", InsufficientPoints)
)

// TransferCandidate keeps a provider's download credentials on the server.
type TransferCandidate struct {
	Title    string
	URL      string
	Password string
	Kind     string
	Query    Query
	Season   int
	Episodes []int
	Through  int
}

package resources

import "errors"

var ErrTransferNotStarted = errors.New("115 转存请求尚未发送")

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

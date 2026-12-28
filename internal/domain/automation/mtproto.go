package automation

import (
	"context"
	"time"
)

// Dialog represents one discovered Telegram target (bot, group, or channel).
type Dialog struct {
	PeerID     Int64String `json:"target_peer_id"`
	AccessHash Int64String `json:"target_access_hash"`
	Username   string      `json:"target_username"`
	Name       string      `json:"target_name"`
	Type       string      `json:"target_type"` // "bot" | "group" | "channel"
	CanSend    bool        `json:"can_send"`
}

// IncomingMessage represents one Telegram message observed by the keyword listener or catch-up fetch.
type IncomingMessage struct {
	PeerID      int64
	PeerType    string
	PeerName    string
	Username    string
	MessageID   int64
	Text        string
	Out         bool
	IsService   bool
	ReceivedAt  time.Time
}

// MTProtoConfig holds decrypted user-session credentials for connecting an MTProtoClient.
type MTProtoConfig struct {
	APIID         int32
	APIHash       string
	SessionString string
	ProxyURL      string
}

// MTProtoClient abstracts Telegram MTProto user-session operations for testability and clean separation.
type MTProtoClient interface {
	DiscoverDialogs(ctx context.Context) ([]Dialog, error)
	SendMessage(ctx context.Context, target Dialog, message string) error
	ListenMessages(ctx context.Context, handler func(IncomingMessage)) error
	Close() error
}

// MTProtoClientFactory creates a connected MTProtoClient for the given user-session config.
type MTProtoClientFactory func(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error)

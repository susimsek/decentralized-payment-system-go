package entity

import (
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

// DiscoveryResult represents a fully verified finalized block for one payment.
type DiscoveryResult struct {
	Height           uint64
	BlockHash        string
	BlockTime        time.Time
	Anchor           checkpoint.State
	TransactionHash  string
	TransactionNonce uint64
	Transfers        []DiscoveredTransfer
}

// DiscoveredTransfer records a finalized on-chain transfer separately from its intent.
type DiscoveredTransfer struct {
	TransactionHash  string
	Sender           string
	AmountWei        string
	Nonce            uint64
	TransactionIndex uint64
}

type PaymentDeposit struct {
	ID               uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	PaymentID        uuid.UUID `gorm:"type:uuid;not null;index" json:"paymentId"`
	TransactionHash  string    `gorm:"size:66;not null;uniqueIndex" json:"transactionHash"`
	TransactionNonce string    `gorm:"type:numeric(20,0);not null" json:"transactionNonce"`
	SenderAddress    string    `gorm:"size:42;not null" json:"senderAddress"`
	AmountWei        string    `gorm:"type:numeric(78,0);not null" json:"amountWei"`
	Classification   string    `gorm:"size:24;not null" json:"classification" enum:"matched,early,late,underpaid,overpaid,duplicate,unexpected_sender" doc:"Relationship to the intent at discovery time; this does not indicate treasury settlement."`
	Timing           string    `gorm:"size:16;not null" json:"timing" enum:"early,on_time,late" doc:"Transfer block time relative to the payment window."`
	AmountRelation   string    `gorm:"size:16;not null" json:"amountRelation" enum:"underpaid,exact,overpaid" doc:"Transfer amount compared to the intent amount."`
	SenderMatches    bool      `gorm:"not null" json:"senderMatches" doc:"Whether the transaction sender is the expected payer."`
	Additional       bool      `gorm:"not null" json:"additional" doc:"Whether another supported finalized transfer to this payment address was recorded earlier."`
	BlockNumber      uint64    `gorm:"not null" json:"blockNumber"`
	TransactionIndex uint64    `gorm:"not null" json:"transactionIndex" doc:"Zero-based transaction position within the block."`
	BlockHash        string    `gorm:"size:66;not null" json:"blockHash"`
	BlockTime        time.Time `gorm:"not null" json:"blockTime" format:"date-time"`
	CreatedAt        time.Time `gorm:"not null" json:"createdAt" format:"date-time"`
}

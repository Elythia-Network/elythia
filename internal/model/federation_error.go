package model

import "time"

// FederationError represents the `federation_error` table: failures of
// federation (inbound deliveries, outbound deliveries and public key fetches)
// with the remote server, coalesced per minute (#4419).
type FederationError struct {
	ID string `gorm:"column:id;type:varchar(32);primaryKey" json:"id"`
	// CreatedAt is when the failure was first seen in its window.
	CreatedAt  time.Time `gorm:"column:createdAt;not null" json:"createdAt"`
	LastSeenAt time.Time `gorm:"column:lastSeenAt;not null" json:"lastSeenAt"`
	Count      int64     `gorm:"column:count;not null;default:1" json:"count"`
	Direction  string    `gorm:"column:direction;type:varchar(16);not null" json:"direction"`
	Host       string    `gorm:"column:host;type:varchar(128);not null" json:"host"`
	ActorURI   *string   `gorm:"column:actorUri;type:varchar(512)" json:"actorUri"`
	// LocalUserID is the local user involved: the signer of an outbound
	// delivery, or the owner of the personal inbox of an inbound one.
	LocalUserID  *string `gorm:"column:localUserId;type:varchar(32)" json:"localUserId"`
	ActivityType *string `gorm:"column:activityType;type:varchar(64)" json:"activityType"`
	ActivityID   *string `gorm:"column:activityId;type:varchar(512)" json:"activityId"`
	Reason       string  `gorm:"column:reason;type:varchar(64);not null" json:"reason"`
	HTTPStatus   *int    `gorm:"column:httpStatus" json:"httpStatus"`
	Message      string  `gorm:"column:message;type:varchar(256);not null;default:''" json:"message"`
	// Verified is whether Host and ActorURI were verified: a verified
	// signature, or a delivery or key fetch this server made. When false they
	// are what an unverified request claimed, which anyone can forge; such a
	// row does not mean that remote server failed. ActivityType and ActivityID
	// of inbound rows are read from the body the sender sent either way.
	Verified bool `gorm:"column:verified;not null;default:false" json:"verified"`
}

// TableName returns the table name.
func (FederationError) TableName() string { return "federation_error" }

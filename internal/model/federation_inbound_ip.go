package model

import "time"

// FederationInboundIP represents the `federation_inbound_ip` table: the
// source IP a remote server delivered from, recorded after its signature was
// verified (#4339).
type FederationInboundIP struct {
	Host        string    `gorm:"column:host;type:varchar(128);primaryKey" json:"host"`
	IP          string    `gorm:"column:ip;type:varchar(128);primaryKey" json:"ip"`
	FirstSeenAt time.Time `gorm:"column:firstSeenAt;not null" json:"firstSeenAt"`
	LastSeenAt  time.Time `gorm:"column:lastSeenAt;not null" json:"lastSeenAt"`
	Count       int64     `gorm:"column:count;not null;default:1" json:"count"`
}

// TableName returns the table name.
func (FederationInboundIP) TableName() string { return "federation_inbound_ip" }

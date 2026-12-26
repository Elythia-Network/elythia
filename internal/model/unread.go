package model

// AntennaUnread represents the `antenna_unread` table: a row exists while the
// antenna has notes its owner has not read. One row per antenna; deleted when
// the owner reads the antenna.
type AntennaUnread struct {
	AntennaID string `gorm:"column:antennaId;type:varchar(32);primaryKey" json:"antennaId"`
	UserID    string `gorm:"column:userId;type:varchar(32);not null" json:"userId"`
}

// TableName overrides GORM's default pluralisation.
func (AntennaUnread) TableName() string { return "antenna_unread" }

// NoteUnread represents the `note_unread` table tracking specified /
// mentioned notes a user has not yet read. Matches the TS schema so /api/i
// can surface hasUnreadSpecifiedNotes without scanning the Redis notification
// stream. IsMentioned is written but not read; hasUnreadMentions comes from
// the notification stream.
type NoteUnread struct {
	ID          string `gorm:"column:id;type:varchar(32);primaryKey" json:"id"`
	UserID      string `gorm:"column:userId;type:varchar(32);not null" json:"userId"`
	NoteID      string `gorm:"column:noteId;type:varchar(32);not null" json:"noteId"`
	NoteUserID  string `gorm:"column:noteUserId;type:varchar(32);not null" json:"noteUserId"`
	IsSpecified bool   `gorm:"column:isSpecified;not null;default:false" json:"isSpecified"`
	IsMentioned bool   `gorm:"column:isMentioned;not null;default:false" json:"isMentioned"`
}

// TableName overrides GORM's default pluralisation.
func (NoteUnread) TableName() string { return "note_unread" }

package xray

type ClientTraffic struct {
	DisconnectEpoch int64  `json:"-" gorm:"not null;default:0"`
	Archived        bool   `json:"archived" gorm:"not null;default:false"`
	Suspended       bool   `json:"suspended" gorm:"not null;default:false"`
	Revision        int64  `json:"-" gorm:"not null;default:0"`
	Id              int    `json:"id" form:"id" gorm:"primaryKey;autoIncrement"`
	InboundId       int    `json:"inboundId" form:"inboundId"`
	Enable          bool   `json:"enable" form:"enable"`
	Email           string `json:"email" form:"email" gorm:"unique"`
	Up              int64  `json:"up" form:"up"`
	Down            int64  `json:"down" form:"down"`
	ExpiryTime      int64  `json:"expiryTime" form:"expiryTime"`
	Total           int64  `json:"total" form:"total"`
}

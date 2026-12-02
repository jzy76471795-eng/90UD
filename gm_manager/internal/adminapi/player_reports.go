package adminapi

import "time"

type PlayerReport struct {
	ID                  int64      `json:"id"`
	RunID               int64      `json:"run_id"`
	ReporterCharacterID int        `json:"reporter_character_id"`
	ReporterName        string     `json:"reporter_name"`
	ReportedAccountID   int        `json:"reported_account_id"`
	ReportedCharacterID int        `json:"reported_character_id"`
	ReportedName        string     `json:"reported_name"`
	DungeonID           int        `json:"dungeon_id"`
	DungeonName         string     `json:"dungeon_name"`
	Difficulty          int        `json:"difficulty"`
	Cleared             bool       `json:"cleared"`
	ExitVerified        bool       `json:"exit_verified"`
	Rooms               int        `json:"rooms"`
	DurationMS          int64      `json:"duration_ms"`
	EndedAt             time.Time  `json:"ended_at"`
	SubmittedAt         time.Time  `json:"submitted_at"`
	Status              string     `json:"status"`
	Reason              string     `json:"reason"`
	Fee                 int64      `json:"fee"`
	ReviewedAt          *time.Time `json:"reviewed_at,omitempty"`
	Reviewer            string     `json:"reviewer,omitempty"`
	RewardGold          int64      `json:"reward_gold"`
	RewardPoints        int64      `json:"reward_points"`
}

const MaxPlayerReportRewardPoints = 99999999

type PlayerReportReview struct {
	Decision     string `json:"decision"`
	RewardPoints int64  `json:"reward_points"`
}

type PlayerReportReviewResult struct {
	ID              int64  `json:"id"`
	Status          string `json:"status"`
	RewardPoints    int64  `json:"reward_points"`
	BannedAccountID int    `json:"banned_account_id,omitempty"`
}

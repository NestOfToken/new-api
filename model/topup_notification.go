package model

import (
	"maps"
	"math"
	"net/mail"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/shopspring/decimal"
)

// Keep recipient lists out of the general settings API and its node-local cache.
// A callback on another node must see a rule removal immediately.
const topUpNotificationKey = "TopUpNotificationRules"

type TopUpNotificationRule struct {
	UserIDs   []int    `json:"user_ids"`
	Emails    []string `json:"emails"`
	Enabled   bool     `json:"enabled"`
	MinAmount float64  `json:"min_amount"`
}

type TopUpNotificationConfig struct {
	Version string                  `json:"version"`
	Rules   []TopUpNotificationRule `json:"rules"`
}

type notificationUser struct {
	ID       int    `json:"id"`
	Username string `json:"username"`
}

type TopUpNotificationSettings struct {
	TopUpNotificationConfig
	Users []notificationUser `json:"users"`
}

func (config TopUpNotificationConfig) validate() error {
	invalid := common.NewMessage("Invalid top-up notification rules")
	if config.Rules == nil || len(config.Rules) > 50 {
		return invalid
	}
	for _, rule := range config.Rules {
		if len(rule.UserIDs) == 0 || len(rule.UserIDs) > 100 || len(rule.Emails) == 0 || len(rule.Emails) > 20 ||
			math.IsNaN(rule.MinAmount) || rule.MinAmount < 0 || rule.MinAmount > 1e9 {
			return invalid
		}
		amount := decimal.NewFromFloat(rule.MinAmount)
		if !amount.Equal(amount.Round(2)) {
			return invalid
		}
		ids := make(map[int]bool)
		for _, id := range rule.UserIDs {
			if id <= 0 || ids[id] {
				return invalid
			}
			ids[id] = true
		}
		emails := make(map[string]bool)
		for _, email := range rule.Emails {
			// Both email transports interpret semicolons as recipient separators.
			key := strings.ToLower(email)
			if len(email) > 254 || strings.ContainsAny(email, ";,\r\n\x00") || emails[key] {
				return invalid
			}
			address, err := mail.ParseAddress(email)
			if err != nil || address.Address != email || address.Name != "" {
				return invalid
			}
			emails[key] = true
		}
	}
	return nil
}

func readTopUpNotifications() (TopUpNotificationConfig, string, error) {
	var row Option
	var config TopUpNotificationConfig
	result := DB.Where(&Option{Key: topUpNotificationKey}).Limit(1).Find(&row)
	if result.Error != nil {
		return config, "", result.Error
	}
	if result.RowsAffected == 0 {
		return TopUpNotificationConfig{Version: "0", Rules: []TopUpNotificationRule{}}, "", nil
	}
	if err := common.UnmarshalJsonStr(row.Value, &config); err != nil {
		return config, "", err
	}
	return config, row.Value, config.validate()
}

func (config TopUpNotificationConfig) settings(requireAll bool) (*TopUpNotificationSettings, error) {
	ids := make(map[int]bool)
	for _, rule := range config.Rules {
		for _, id := range rule.UserIDs {
			ids[id] = true
		}
	}
	settings := &TopUpNotificationSettings{TopUpNotificationConfig: config, Users: []notificationUser{}}
	// Resolve names for display only. A renamed account keeps its rules and a
	// deleted account never transfers its rules to a new owner of the name.
	for batch := range slices.Chunk(slices.Sorted(maps.Keys(ids)), 500) {
		var users []notificationUser
		if err := DB.Model(&User{}).Select("id", "username").Where("id IN ?", batch).Order("id").Find(&users).Error; err != nil {
			return nil, err
		}
		if requireAll && len(users) != len(batch) {
			return nil, common.NewMessage("Some selected users no longer exist")
		}
		settings.Users = append(settings.Users, users...)
	}
	return settings, nil
}

func GetTopUpNotifications() (*TopUpNotificationSettings, error) {
	config, _, err := readTopUpNotifications()
	if err != nil {
		return nil, err
	}
	return config.settings(false)
}

func SaveTopUpNotifications(config TopUpNotificationConfig) (*TopUpNotificationSettings, error) {
	if err := config.validate(); err != nil {
		return nil, err
	}
	current, previous, err := readTopUpNotifications()
	if err != nil {
		return nil, err
	}
	conflict := common.NewMessage("Notification rules changed. Reload and try again.")
	if config.Version != current.Version {
		return nil, conflict
	}
	config.Version = common.GetUUID()
	settings, err := config.settings(true)
	if err != nil {
		return nil, err
	}
	data, err := common.Marshal(config)
	if err != nil {
		return nil, err
	}
	// Compare and swap the full row so concurrent administrators cannot
	// silently overwrite each other's edits, including on the first save.
	row := Option{Key: topUpNotificationKey}
	if previous == "" {
		row.Value = string(data)
		if err := DB.Create(&row).Error; err != nil {
			if _, value, readErr := readTopUpNotifications(); readErr == nil && value != "" {
				return nil, conflict
			}
			return nil, err
		}
	} else {
		result := DB.Model(&row).Where("value = ?", previous).Update("value", string(data))
		if result.Error != nil {
			return nil, result.Error
		}
		if result.RowsAffected != 1 {
			return nil, conflict
		}
	}
	return settings, nil
}

func (config TopUpNotificationConfig) recipients(userID int, amount float64) []string {
	var recipients []string
	seen := make(map[string]bool)
	for _, rule := range config.Rules {
		if !rule.Enabled || amount < rule.MinAmount || !slices.Contains(rule.UserIDs, userID) {
			continue
		}
		for _, email := range rule.Emails {
			key := strings.ToLower(email)
			if !seen[key] {
				seen[key] = true
				recipients = append(recipients, email)
			}
		}
	}
	return recipients
}

package model

import (
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/shopspring/decimal"
)

// Called only by the transaction winner, after the wallet credit commits.
// Read the rules on the primary DB before handing immutable mail to a worker.
func notifyTopUp(order TopUp) {
	config, _, err := readTopUpNotifications()
	if err != nil {
		common.SysError(common.LogText("topup notification failed user_id=%d stage=%s", order.UserId, "rules"))
		return
	}
	if len(config.Rules) == 0 {
		return
	}
	// Epay can retain more precision than it sends to the gateway. Use the
	// same two decimal places for the order threshold and the displayed amount.
	amount := strconv.FormatFloat(order.Money, 'f', 2, 64)
	orderAmount, err := strconv.ParseFloat(amount, 64)
	if err != nil {
		return
	}
	recipients := config.recipients(order.UserId, orderAmount)
	if len(recipients) == 0 {
		return
	}
	var user User
	if err := DB.Select("username", "quota").First(&user, order.UserId).Error; err != nil {
		common.SysError(common.LogText("topup notification failed user_id=%d stage=%s", order.UserId, "user"))
		return
	}

	// Legacy orders store the wallet history amount but not a currency.
	method := order.PaymentMethod
	switch order.PaymentProvider {
	case "native_wechat":
		amount, method = "¥"+amount, i18n.Translate("", i18n.MsgTopUpNotificationWeChat)
	case "native_alipay":
		amount, method = "¥"+amount, i18n.Translate("", i18n.MsgTopUpNotificationAlipay)
	}
	creditedAt := time.Unix(order.CompleteTime, 0).In(time.FixedZone("UTC+8", 8*3600))
	subject := i18n.Translate("", i18n.MsgTopUpNotificationTitle, map[string]any{
		"Site": common.ResolveSystemName(common.SystemName), "User": user.Username, "Amount": amount,
	})
	subject = strings.Join(strings.Fields(subject), " ")
	body := i18n.Translate("", i18n.MsgTopUpNotificationBody, map[string]any{
		"User": html.EscapeString(user.Username), "ID": order.UserId, "Amount": amount,
		"Method": html.EscapeString(method), "Time": creditedAt.Format("2006-01-02 15:04:05 -07:00"),
		"Balance": html.EscapeString(logger.FormatQuota(user.Quota)),
	})
	if IsNativePaymentProvider(order.PaymentProvider) {
		start := time.Date(creditedAt.Year(), creditedAt.Month(), creditedAt.Day(), 0, 0, 0, 0, creditedAt.Location())
		var cents int64
		err := DB.Model(&NativePaymentOrder{}).Select("COALESCE(SUM(amount_cents), 0)").
			Where("user_id = ? AND kind = ? AND currency = ? AND fulfillment_state = ?", order.UserId, "topup", "CNY", NativeFulfillmentComplete).
			Where("completed_at BETWEEN ? AND ?", start.Unix(), order.CompleteTime).Scan(&cents).Error
		if err == nil {
			body += i18n.Translate("", i18n.MsgTopUpNotificationDaily, map[string]any{"Total": "¥" + decimal.New(cents, -2).StringFixed(2)})
		} else {
			common.SysError(common.LogText("topup notification failed user_id=%d stage=%s", order.UserId, "daily_total"))
		}
	}
	queueTopUpEmails(order.UserId, recipients, subject, body)
}

// The transport is asynchronous and isolated per recipient. Do not retry a
// failed SMTP response automatically: the provider may have accepted the mail.
var queueTopUpEmails = func(userID int, recipients []string, subject, body string) {
	gopool.Go(func() {
		for _, recipient := range recipients {
			if err := common.SendEmail(subject, recipient, body); err != nil {
				common.SysError(common.LogText("topup notification failed user_id=%d stage=%s", userID, "delivery"))
			}
		}
	})
}

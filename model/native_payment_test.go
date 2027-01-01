package model

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

func nativePaymentTestOrder(userID int, reference string) *NativePaymentOrder {
	return &NativePaymentOrder{
		TradeNo: reference, UserID: userID, IdempotencyKey: reference, RequestHash: strings.Repeat("a", 64),
		Provider: "wechat", ConfigVersion: "test-v1", MerchantID: "merchant", AppID: "app", Kind: "topup", Scene: "native",
		AmountCents: 1990, Currency: "CNY", CreditQuota: 12345, ExpiresAt: common.GetTimestamp() + 600,
	}
}

func nativePaymentTestEvidence(order *NativePaymentOrder) NativePaymentEvidence {
	return NativePaymentEvidence{TradeNo: order.TradeNo, Provider: order.Provider, MerchantID: order.MerchantID, AppID: order.AppID, ProviderTradeNo: "official-" + order.TradeNo, Currency: order.Currency, AmountCents: order.AmountCents}
}

func TestTopUpNotificationUsesChargedPrecisionAndSkipsReplays(t *testing.T) {
	truncateTables(t)
	require.NoError(t, i18n.Init())
	require.NoError(t, DB.AutoMigrate(&Option{}))
	previousQueue, previousLanguage := queueTopUpEmails, common.DefaultLanguage
	common.DefaultLanguage = i18n.LangZhCN
	t.Cleanup(func() {
		queueTopUpEmails, common.DefaultLanguage = previousQueue, previousLanguage
		require.NoError(t, DB.Delete(&Option{Key: topUpNotificationKey}).Error)
	})
	user := insertUserForPaymentGuardTest(t, 511, 0)
	_, err := SaveTopUpNotifications(TopUpNotificationConfig{Version: "0", Rules: []TopUpNotificationRule{
		{UserIDs: []int{user.Id}, Enabled: true, Emails: []string{"ops@example.org"}, MinAmount: 10},
	}})
	require.NoError(t, err)
	var messages []string
	queueTopUpEmails = func(_ int, _ []string, subject, body string) {
		assert.Contains(t, subject, "充值到账 10.00")
		messages = append(messages, body)
	}
	order := createEpayTestOrder(t, user.Id, "epay-rounding", PaymentProviderEpay, common.TopUpStatusPending)
	require.NoError(t, DB.Model(&order).Update("money", 9.999).Error)
	for range 2 {
		_, err = RechargeEpay(order.TradeNo, "<method>", "")
		require.NoError(t, err)
	}
	require.Len(t, messages, 1)
	assert.Contains(t, messages[0], "&lt;method&gt;")
	order = createEpayTestOrder(t, user.Id, "admin-completion", PaymentProviderEpay, common.TopUpStatusPending)
	for range 2 {
		require.NoError(t, ManualCompleteTopUp(order.TradeNo, ""))
	}
	assert.Len(t, messages, 2)
}

func TestTopUpNotificationRecipientValidation(t *testing.T) {
	truncateTables(t)
	require.NoError(t, DB.AutoMigrate(&Option{}))
	t.Cleanup(func() {
		require.NoError(t, DB.Delete(&Option{Key: topUpNotificationKey}).Error)
	})
	require.Error(t, UpdateOption(topUpNotificationKey, "{}"))
	require.Error(t, UpdateOptionsBulk(map[string]string{"topupnotificationrules ": "{}"}))
	alice := User{Username: "alice", AffCode: "alice", Status: common.UserStatusEnabled}
	bob := User{Username: "bob", AffCode: "bob", Status: common.UserStatusEnabled}
	require.NoError(t, DB.Create(&alice).Error)
	require.NoError(t, DB.Create(&bob).Error)
	config := TopUpNotificationConfig{Version: "0", Rules: []TopUpNotificationRule{
		{UserIDs: []int{alice.Id, bob.Id}, Enabled: true, Emails: []string{"shared@example.org"}},
		{UserIDs: []int{bob.Id}, Enabled: true, Emails: []string{"bob-only@example.org"}},
	}}
	for _, invalid := range []TopUpNotificationRule{
		{UserIDs: []int{}, Emails: []string{"a@example.org"}},
		{UserIDs: []int{alice.Id}, Emails: []string{"a@example.org"}, MinAmount: -1},
		{UserIDs: []int{alice.Id}, Emails: []string{"a@example.org"}, MinAmount: 0.001},
		{UserIDs: []int{alice.Id}, Emails: []string{"bad"}},
		{UserIDs: []int{alice.Id}, Emails: []string{"One <one@example.org>"}},
		{UserIDs: []int{alice.Id}, Emails: []string{"a@example.org;other@example.org"}},
		{UserIDs: []int{alice.Id}, Emails: []string{"a@example.org\r\nBcc: other@example.org"}},
		{UserIDs: []int{alice.Id}, Emails: []string{"a@example.org", "A@example.org"}},
	} {
		_, err := SaveTopUpNotifications(TopUpNotificationConfig{Version: "0", Rules: []TopUpNotificationRule{invalid}})
		require.ErrorContains(t, err, "Invalid top-up notification rules")
	}
	saved, err := SaveTopUpNotifications(config)
	require.NoError(t, err)
	require.NoError(t, DB.Model(&alice).Update("username", "new-alice").Error)
	reloaded, err := GetTopUpNotifications()
	require.NoError(t, err)
	assert.Equal(t, saved.Version, reloaded.Version)
	require.Len(t, reloaded.Users, 2)
	assert.Equal(t, "new-alice", reloaded.Users[0].Username)
	assert.Equal(t, []string{"shared@example.org"}, reloaded.recipients(alice.Id, 1))
	assert.Equal(t, []string{"shared@example.org", "bob-only@example.org"}, reloaded.recipients(bob.Id, 1))
	assert.Empty(t, reloaded.recipients(bob.Id+1, 1))
	require.NoError(t, DB.Delete(&bob).Error)
	_, err = SaveTopUpNotifications(reloaded.TopUpNotificationConfig)
	require.ErrorContains(t, err, "Some selected users no longer exist")
}

// This is the v1.0.0-rc.47 SubscriptionPlan schema: git diff between that
// release and the pre-change HEAD contains no changes to subscription.go.
func nativePaymentLegacyPlan() reflect.Value {
	planType := reflect.TypeFor[SubscriptionPlan]()
	var fields []reflect.StructField
	for i := range planType.NumField() {
		field := planType.Field(i)
		if field.Name != "CNYPriceCents" {
			fields = append(fields, field)
		}
	}
	legacy := reflect.New(reflect.StructOf(fields))
	legacy.Elem().FieldByName("Id").SetInt(91)
	legacy.Elem().FieldByName("Title").SetString("Existing USD plan")
	legacy.Elem().FieldByName("PriceAmount").SetFloat(12.5)
	legacy.Elem().FieldByName("Currency").SetString("USD")
	return legacy
}

func TestNativePaymentSQLitePlanMigration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	previousDB, previousType := DB, common.MainDatabaseType()
	DB = db
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	t.Cleanup(func() { DB = previousDB; common.SetMainDatabaseType(previousType); require.NoError(t, sqlDB.Close()) })
	for range 2 {
		require.NoError(t, ensureSubscriptionPlanTableSQLite())
	}
	assert.True(t, db.Migrator().HasColumn(&SubscriptionPlan{}, "cny_price_cents"))
	require.NoError(t, db.Migrator().DropTable(&SubscriptionPlan{}))
	legacy := nativePaymentLegacyPlan()
	require.NoError(t, db.Table("subscription_plans").AutoMigrate(legacy.Interface()))
	require.NoError(t, db.Table("subscription_plans").Create(legacy.Interface()).Error)
	for range 2 {
		require.NoError(t, ensureSubscriptionPlanTableSQLite())
	}
	var plan SubscriptionPlan
	require.NoError(t, db.First(&plan, 91).Error)
	assert.Equal(t, "USD", plan.Currency)
	assert.Equal(t, 12.5, plan.PriceAmount)
	assert.Zero(t, plan.CNYPriceCents)
}

func TestNativePaymentDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var dialector gorm.Dialector
			switch dialect {
			case "sqlite":
				dialector = sqlite.Open(":memory:")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				dialector = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				dialector = postgres.Open(dsn)
			}
			db, err := gorm.Open(dialector, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "nativepay_test_"}, Logger: logger.Default.LogMode(logger.Silent)})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(4)
			if dialect == "sqlite" {
				sqlDB.SetMaxOpenConns(1)
			}
			previousDB, previousType := DB, common.MainDatabaseType()
			previousMode, previousRedis, previousBatch := NativePaymentWalletMode(), common.RedisEnabled, common.BatchUpdateEnabled
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			SetNativePaymentWalletMode(true)
			common.RedisEnabled, common.BatchUpdateEnabled = false, false
			models := []any{&NativePaymentBill{}, &NativePaymentRefund{}, &NativePaymentOrder{}, &TopUp{}, &SubscriptionOrder{}, &UserSubscription{}, &SubscriptionPlan{}, &User{}, &Option{}}
			t.Cleanup(func() {
				for _, model := range models {
					require.NoError(t, db.Migrator().DropTable(model))
				}
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				SetNativePaymentWalletMode(previousMode)
				common.RedisEnabled, common.BatchUpdateEnabled = previousRedis, previousBatch
				require.NoError(t, sqlDB.Close())
			})
			for _, model := range models {
				require.NoError(t, db.Migrator().DropTable(model))
			}
			versionSQL := "SELECT version()"
			if dialect == "sqlite" {
				versionSQL = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionSQL).Scan(&version).Error)
			t.Logf("database version: %s", version)

			// Reconstruct the existing plan schema without the one new column.
			// All original fields/tags are retained; existing data must survive two
			// subsequent migrations with the new explicit CNY price defaulting off.
			legacy := nativePaymentLegacyPlan()
			planTable := db.NamingStrategy.TableName("SubscriptionPlan")
			require.NoError(t, db.Table(planTable).AutoMigrate(legacy.Interface()))
			require.NoError(t, db.Table(planTable).Create(legacy.Interface()).Error)
			// Preserve existing subscriptions while adding nullable snapshot fields.
			subscriptionType := reflect.TypeFor[UserSubscription]()
			var subscriptionFields []reflect.StructField
			for i := range subscriptionType.NumField() {
				field := subscriptionType.Field(i)
				if field.Name != "NativeResetSnapshot" && field.Name != "ResetPeriod" && field.Name != "ResetCustomSeconds" {
					subscriptionFields = append(subscriptionFields, field)
				}
			}
			legacySubscription := reflect.New(reflect.StructOf(subscriptionFields))
			legacySubscription.Elem().FieldByName("Id").SetInt(91)
			legacySubscription.Elem().FieldByName("UserId").SetInt(91)
			legacySubscription.Elem().FieldByName("PlanId").SetInt(91)
			legacySubscription.Elem().FieldByName("AmountTotal").SetInt(700)
			subscriptionTable := db.NamingStrategy.TableName("UserSubscription")
			require.NoError(t, db.Table(subscriptionTable).AutoMigrate(legacySubscription.Interface()))
			require.NoError(t, db.Table(subscriptionTable).Create(legacySubscription.Interface()).Error)
			for range 2 {
				require.NoError(t, db.AutoMigrate(models...))
			}
			var existing SubscriptionPlan
			require.NoError(t, db.First(&existing, 91).Error)
			assert.Equal(t, "USD", existing.Currency)
			assert.Equal(t, 12.5, existing.PriceAmount)
			assert.Zero(t, existing.CNYPriceCents)
			var existingSubscription UserSubscription
			require.NoError(t, db.First(&existingSubscription, 91).Error)
			assert.EqualValues(t, 700, existingSubscription.AmountTotal)
			assert.False(t, existingSubscription.NativeResetSnapshot)
			assert.Empty(t, existingSubscription.ResetPeriod)

			user := User{Username: "native-pay-test", Status: common.UserStatusEnabled, Quota: 0}
			require.NoError(t, db.Create(&user).Error)
			require.NoError(t, i18n.Init())
			config, err := GetTopUpNotifications()
			require.NoError(t, err)
			require.Empty(t, config.Rules)
			config.Rules = []TopUpNotificationRule{
				{UserIDs: []int{user.Id}, Enabled: true, Emails: []string{"ops@example.org"}, MinAmount: 19.90},
				{UserIDs: []int{user.Id}, Enabled: true, Emails: []string{"OPS@example.org", "team@example.org"}},
				{UserIDs: []int{user.Id}, Enabled: true, Emails: []string{"large@example.org"}, MinAmount: 19.91},
				{UserIDs: []int{user.Id}, Enabled: false, Emails: []string{"disabled@example.org"}},
			}
			saved, err := SaveTopUpNotifications(config.TopUpNotificationConfig)
			require.NoError(t, err)
			require.Len(t, saved.Users, 1)
			assert.Equal(t, user.Username, saved.Users[0].Username)
			_, err = SaveTopUpNotifications(config.TopUpNotificationConfig)
			require.ErrorContains(t, err, "Notification rules changed")
			originalQueue := queueTopUpEmails
			t.Cleanup(func() { queueTopUpEmails = originalQueue })
			var mailMu sync.Mutex
			var messages []string
			queueTopUpEmails = func(id int, recipients []string, subject, body string) {
				mailMu.Lock()
				defer mailMu.Unlock()
				assert.Equal(t, user.Id, id)
				assert.Equal(t, []string{"ops@example.org", "team@example.org"}, recipients)
				assert.Contains(t, subject, user.Username)
				assert.Contains(t, subject, "¥19.90")
				assert.Contains(t, body, i18n.Translate("", i18n.MsgTopUpNotificationWeChat))
				messages = append(messages, body)
			}
			order, created, err := CreateNativePaymentOrder(nativePaymentTestOrder(user.Id, "native-topup"))
			require.NoError(t, err)
			require.True(t, created)
			same, created, err := CreateNativePaymentOrder(nativePaymentTestOrder(user.Id, "native-topup"))
			require.NoError(t, err)
			assert.False(t, created)
			assert.Equal(t, order.ID, same.ID)
			conflict := nativePaymentTestOrder(user.Id, "native-topup")
			conflict.RequestHash = strings.Repeat("b", 64)
			_, _, err = CreateNativePaymentOrder(conflict)
			assert.ErrorIs(t, err, ErrNativePaymentConflict)
			_, err = GetNativePaymentOrder(order.TradeNo, user.Id+1)
			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
			assert.ErrorIs(t, ManualCompleteTopUp(order.TradeNo, ""), ErrNativePaymentMismatch)
			assert.ErrorIs(t, FulfillNativePayment(order.TradeNo), ErrNativePaymentInvalid)

			for _, field := range []string{"merchant", "app", "provider", "amount", "currency"} {
				evidence := nativePaymentTestEvidence(order)
				switch field {
				case "merchant":
					evidence.MerchantID = "wrong"
				case "app":
					evidence.AppID = "wrong"
				case "provider":
					evidence.Provider = "alipay"
				case "amount":
					evidence.AmountCents--
				case "currency":
					evidence.Currency = "USD"
				}
				assert.ErrorIs(t, MarkNativePaymentPaid(evidence), ErrNativePaymentMismatch, field)
			}
			require.NoError(t, MarkNativePaymentPaid(nativePaymentTestEvidence(order)))
			require.NoError(t, MarkNativePaymentPaid(nativePaymentTestEvidence(order)))
			require.NoError(t, MarkNativePaymentClosed(order.TradeNo))
			paid, err := GetNativePaymentOrder(order.TradeNo, user.Id)
			require.NoError(t, err)
			assert.Equal(t, NativePaymentPaid, paid.PaymentState)
			assert.Equal(t, NativeFulfillmentPending, paid.FulfillmentState)
			assert.Empty(t, messages, "payment evidence alone does not credit the wallet")

			previousThreshold := common.QuotaRemindThreshold
			common.QuotaRemindThreshold = order.CreditQuota
			t.Cleanup(func() {
				common.QuotaRemindThreshold = previousThreshold
				common.RedisEnabled = false
				require.NoError(t, ClearWalletQuotaReminder(user.Id))
			})
			require.NoError(t, ClearWalletQuotaReminder(user.Id))
			due, err := ClaimWalletQuotaReminder(user.Id, true)
			require.NoError(t, err)
			require.True(t, due)

			var wg sync.WaitGroup
			errors := make(chan error, 2)
			for range 2 {
				wg.Go(func() { errors <- FulfillNativePayment(order.TradeNo) })
			}
			wg.Wait()
			close(errors)
			for err := range errors {
				require.NoError(t, err)
			}
			quota, err := GetUserQuota(user.Id, true)
			require.NoError(t, err)
			assert.Equal(t, order.CreditQuota, quota)
			require.NoError(t, DecreaseUserQuota(user.Id, 1, false))
			due, err = ClaimWalletQuotaReminder(user.Id, true)
			require.NoError(t, err)
			assert.True(t, due, "a top-up reaching the threshold must rearm the next low-balance reminder")
			topup := GetTopUpByTradeNo(order.TradeNo)
			require.NotNil(t, topup)
			assert.Equal(t, common.TopUpStatusSuccess, topup.Status)
			assert.Equal(t, "native_wechat", topup.PaymentProvider)
			require.Len(t, messages, 1, "concurrent fulfillment queues one email per recipient")
			assert.Equal(t, 2, strings.Count(messages[0], "¥19.90"), "order and daily total")
			_, err = PrepareNativePaymentRefund(order.TradeNo, "unsafe-refund", 1)
			assert.ErrorIs(t, err, ErrNativeRefundReview)

			// One official transaction cannot fund a different order.
			other, _, err := CreateNativePaymentOrder(nativePaymentTestOrder(user.Id, "native-other"))
			require.NoError(t, err)
			reused := nativePaymentTestEvidence(other)
			reused.ProviderTradeNo = nativePaymentTestEvidence(order).ProviderTradeNo
			require.Error(t, MarkNativePaymentPaid(reused))
			other, err = GetNativePaymentOrder(other.TradeNo, user.Id)
			require.NoError(t, err)
			assert.Equal(t, NativePaymentPending, other.PaymentState)

			// Delivery failure preserves payment, rolls back quota and can recover.
			require.NoError(t, MarkNativePaymentPaid(nativePaymentTestEvidence(other)))
			require.NoError(t, db.Model(&user).Update("quota", common.MaxWalletQuota).Error)
			require.NoError(t, FulfillNativePayment(order.TradeNo))
			assert.ErrorIs(t, FulfillNativePayment(other.TradeNo), ErrTopUpQuotaLimitExceeded)
			other, err = GetNativePaymentOrder(other.TradeNo, user.Id)
			require.NoError(t, err)
			assert.Equal(t, NativePaymentPaid, other.PaymentState)
			assert.Equal(t, NativeFulfillmentPending, other.FulfillmentState)
			require.NoError(t, db.Model(&user).Updates(map[string]any{"quota": 0, "status": common.UserStatusDisabled}).Error)
			due, err = ClaimWalletQuotaReminder(user.Id, true)
			require.NoError(t, err)
			assert.False(t, due, "replayed and failed deliveries must leave an existing reminder in place")
			assert.ErrorIs(t, FulfillNativePayment(other.TradeNo), ErrNativePaymentInvalid)
			assert.Len(t, messages, 1, "rolled-back credits must not notify")
			require.NoError(t, db.Model(&user).Update("status", common.UserStatusEnabled).Error)
			common.QuotaRemindThreshold = other.CreditQuota + 1
			require.NoError(t, FulfillNativePayment(other.TradeNo))
			due, err = ClaimWalletQuotaReminder(user.Id, true)
			require.NoError(t, err)
			assert.False(t, due, "a top-up below the threshold must not rearm the reminder")

			plan := SubscriptionPlan{Title: "Snapshot plan", PriceAmount: 12, Currency: "USD", CNYPriceCents: 8800, DurationUnit: SubscriptionDurationMonth, DurationValue: 1, Enabled: true, TotalAmount: 500, MaxPurchasePerUser: 1, QuotaResetPeriod: SubscriptionResetCustom, QuotaResetCustomSeconds: 60}
			require.NoError(t, db.Create(&plan).Error)
			subOrder := nativePaymentTestOrder(user.Id, "native-subscription")
			subOrder.Kind, subOrder.PlanID, subOrder.AmountCents = "subscription", plan.Id, plan.CNYPriceCents
			subOrder, _, err = CreateNativePaymentOrder(subOrder)
			require.NoError(t, err)
			second := *subOrder
			second.TradeNo, second.IdempotencyKey = "native-subscription-second", "native-subscription-second"
			_, _, err = CreateNativePaymentOrder(&second)
			require.Error(t, err, "pending payment reserves the limited purchase slot")
			require.NoError(t, db.Model(&plan).Updates(map[string]any{"total_amount": 999, "cny_price_cents": 9900}).Error)
			require.NoError(t, MarkNativePaymentPaid(nativePaymentTestEvidence(subOrder)))
			require.NoError(t, FulfillNativePayment(subOrder.TradeNo))
			require.NoError(t, FulfillNativePayment(subOrder.TradeNo))
			require.Len(t, messages, 2, "recovered credit notifies once, subscriptions never notify")
			saved.Rules = []TopUpNotificationRule{}
			_, err = SaveTopUpNotifications(saved.TopUpNotificationConfig)
			require.NoError(t, err)
			var subscriptions []UserSubscription
			require.NoError(t, db.Where("user_id = ?", user.Id).Find(&subscriptions).Error)
			require.Len(t, subscriptions, 1)
			assert.EqualValues(t, 500, subscriptions[0].AmountTotal)
			assert.True(t, subscriptions[0].NativeResetSnapshot)
			assert.EqualValues(t, 60, subscriptions[0].ResetCustomSeconds)
			plan.QuotaResetPeriod = SubscriptionResetNever
			subscriptions[0].AmountUsed = 100
			require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
				return maybeResetUserSubscriptionWithPlanTx(tx, &subscriptions[0], &plan, subscriptions[0].NextResetTime)
			}))
			assert.Zero(t, subscriptions[0].AmountUsed, "subsequent reset uses the purchased schedule")
			assert.Equal(t, SubscriptionResetNever, plan.QuotaResetPeriod, "cached plan must not be mutated")

			refundOrder, _, err := CreateNativePaymentOrder(nativePaymentTestOrder(user.Id, "native-refundable"))
			require.NoError(t, err)
			require.NoError(t, MarkNativePaymentPaid(nativePaymentTestEvidence(refundOrder)))
			refund, err := PrepareNativePaymentRefund(refundOrder.TradeNo, "native-refund", 1)
			require.NoError(t, err)
			assert.ErrorIs(t, FulfillNativePayment(refundOrder.TradeNo), ErrNativePaymentInvalid)
			retried, err := PrepareNativePaymentRefund(refundOrder.TradeNo, "different-refund-number", 1)
			require.NoError(t, err)
			assert.Equal(t, refund.RefundNo, retried.RefundNo)
			assert.Equal(t, NativeRefundPending, retried.Status)
			assert.ErrorIs(t, CompleteNativePaymentRefund(refund.RefundNo, "official-refund", refund.AmountCents-1), ErrNativePaymentMismatch)
			require.NoError(t, CompleteNativePaymentRefund(refund.RefundNo, "official-refund", refund.AmountCents))
			require.NoError(t, CompleteNativePaymentRefund(refund.RefundNo, "official-refund", refund.AmountCents))
			assert.ErrorIs(t, FulfillNativePayment(refundOrder.TradeNo), ErrNativePaymentInvalid)
			refunded, err := GetNativePaymentOrder(refundOrder.TradeNo, user.Id)
			require.NoError(t, err)
			assert.Equal(t, NativeFulfillmentRefunded, refunded.FulfillmentState)
			failedOrder, _, err := CreateNativePaymentOrder(nativePaymentTestOrder(user.Id, "native-failed-refund"))
			require.NoError(t, err)
			require.NoError(t, MarkNativePaymentPaid(nativePaymentTestEvidence(failedOrder)))
			failedRefund, err := PrepareNativePaymentRefund(failedOrder.TradeNo, "failed-refund", 1)
			require.NoError(t, err)
			require.NoError(t, FailNativePaymentRefund(failedRefund.RefundNo))
			_, err = PrepareNativePaymentRefund(failedOrder.TradeNo, "new-refund", 1)
			assert.ErrorIs(t, err, ErrNativeRefundReview, "terminal refunds cannot reuse their official request number")
			require.NoError(t, FulfillNativePayment(failedOrder.TradeNo), "authoritative failed refund releases delivery")
			assert.Len(t, messages, 2, "cleared rules take effect on the next credit")

			// Native wallet mode must bypass Redis and the delayed database queue.
			common.RedisEnabled, common.BatchUpdateEnabled = true, true
			require.NoError(t, db.Model(&user).Update("quota", 100).Error)
			require.NoError(t, IncreaseUserQuota(user.Id, 50, false))
			reserved, err := TryReserveUserQuota(user.Id, 120)
			require.NoError(t, err)
			assert.True(t, reserved)
			require.NoError(t, DecreaseUserQuota(user.Id, 10, false))
			quota, err = GetUserQuota(user.Id, false)
			require.NoError(t, err)
			assert.Equal(t, 20, quota)
			reserved, err = TryReserveUserQuota(user.Id, 21)
			require.NoError(t, err)
			assert.False(t, reserved)
			batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
			queued := batchUpdateStores[BatchUpdateTypeUserQuota][user.Id]
			batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()
			assert.Zero(t, queued)
			common.RedisEnabled, common.BatchUpdateEnabled = false, false
			queuedRefunds := []NativePaymentRefund{
				{TradeNo: "fair-first", RefundNo: "fair-first", Status: NativeRefundPending},
				{TradeNo: "fair-second", RefundNo: "fair-second", Status: NativeRefundPending},
			}
			require.NoError(t, db.Create(&queuedRefunds).Error)
			dueRefunds, err := ListPendingNativePaymentRefunds(1)
			require.NoError(t, err)
			require.Len(t, dueRefunds, 1)
			assert.Equal(t, "fair-first", dueRefunds[0].RefundNo)
			require.NoError(t, RescheduleNativePaymentRefund("fair-first", common.GetTimestamp()+120, "refund_recovery_pending"))
			dueRefunds, err = ListPendingNativePaymentRefunds(1)
			require.NoError(t, err)
			require.Len(t, dueRefunds, 1)
			assert.Equal(t, "fair-second", dueRefunds[0].RefundNo, "an uncertain refund cannot starve later refunds")

			bill, claimed, err := ClaimNativePaymentBill("test-v1", "2026-11-05")
			require.NoError(t, err)
			assert.True(t, claimed)
			sameBill, claimed, err := ClaimNativePaymentBill("test-v1", "2026-11-05")
			require.NoError(t, err)
			assert.False(t, claimed)
			assert.Equal(t, bill.ID, sameBill.ID)
			bill.Status, bill.Findings, bill.EntryCount, bill.PaymentCents = "matched", "[]", 1, 1990
			require.NoError(t, FinishNativePaymentBill(bill))
			assert.ErrorIs(t, FinishNativePaymentBill(bill), ErrNativePaymentConflict, "a consumed lease cannot overwrite another result")
			_, claimed, err = ClaimNativePaymentBill("test-v1", "2026-11-05")
			require.NoError(t, err)
			assert.False(t, claimed)
			bills, billCount, err := ListNativePaymentBills(0, 10)
			require.NoError(t, err)
			require.Len(t, bills, 1)
			assert.EqualValues(t, 1, billCount)
			assert.EqualValues(t, 1990, bills[0].PaymentCents)

			// Re-running migration after real payments preserves their constraints.
			for range 2 {
				require.NoError(t, db.AutoMigrate(&NativePaymentOrder{}, &NativePaymentRefund{}, &NativePaymentBill{}))
			}
			duplicate := *order
			duplicate.ID, duplicate.IdempotencyKey = 0, "duplicate-trade"
			require.Error(t, db.Create(&duplicate).Error)
			t.Logf("%s: legacy plan upgrade, repeated migration, payment replay, recovery, subscription snapshot, refund and wallet mode passed", fmt.Sprint(dialect))
		})
	}
}

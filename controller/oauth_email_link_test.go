package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/oauth"
	"github.com/QuantumNous/new-api/service/authz"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func setupEmailLinkTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.TwoFA{}))
	require.NoError(t, authz.Init(db))
	require.NoError(t, i18n.Init())
	previousRegister := common.RegisterEnabled
	common.RegisterEnabled = true
	t.Cleanup(func() { common.RegisterEnabled = previousRegister })
	return db
}

func googleSignIn(t *testing.T, sub string, email string, verified bool) (*model.User, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	return findOrCreateOAuthUser(c, &oauth.OIDCProvider{}, &oauth.OAuthUser{
		ProviderUserID: sub, DisplayName: "Google Name", Email: email, EmailVerified: verified,
	}, "")
}

func TestGoogleSignInOpensTheAccountThatHoldsTheSameEmail(t *testing.T) {
	db := setupEmailLinkTestDB(t)
	teacher := model.User{
		Username: "aic12_ab12cd", DisplayName: "Nguyễn T Hồng Nhung", Email: "co.nhung@truong.edu.vn", AffCode: "T1",
		Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Quota: 961538, AuthVersion: 1,
	}
	require.NoError(t, db.Create(&teacher).Error)

	first, err := googleSignIn(t, "google-1", "Co.Nhung@Truong.edu.vn", true)
	require.NoError(t, err)
	assert.Equal(t, teacher.Id, first.Id)
	second, err := googleSignIn(t, "google-1", "co.nhung@truong.edu.vn", true)
	require.NoError(t, err)
	assert.Equal(t, teacher.Id, second.Id)

	var stored model.User
	require.NoError(t, db.First(&stored, teacher.Id).Error)
	assert.Equal(t, "google-1", stored.OidcId)
	assert.Equal(t, 961538, stored.Quota)
	assert.Equal(t, "Nguyễn T Hồng Nhung", stored.DisplayName)
	var count int64
	require.NoError(t, db.Model(&model.User{}).Count(&count).Error)
	assert.EqualValues(t, 1, count)
}

func TestGoogleSignInDoesNotJoinAnAccountItMustNotTake(t *testing.T) {
	cases := map[string]struct {
		change   func(*model.User)
		verified bool
		twoFA    bool
	}{
		"provider did not verify the email": {change: func(*model.User) {}, verified: false},
		"administrator":                     {change: func(u *model.User) { u.Role = common.RoleRootUser }, verified: true},
		"nobody proved the stored email":    {change: func(u *model.User) { u.EmailUnverified = true }, verified: true},
		"tied to another Google account":    {change: func(u *model.User) { u.OidcId = "google-old" }, verified: true},
		"two-factor account":                {change: func(*model.User) {}, verified: true, twoFA: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			db := setupEmailLinkTestDB(t)
			holder := model.User{
				Username: "holder", Email: "holder@gmail.com", AffCode: "H1", AuthVersion: 1,
				Role: common.RoleCommonUser, Status: common.UserStatusEnabled,
			}
			tc.change(&holder)
			require.NoError(t, db.Create(&holder).Error)
			if tc.twoFA {
				require.NoError(t, db.Create(&model.TwoFA{UserId: holder.Id, Secret: "s", IsEnabled: true}).Error)
			}

			_, err := googleSignIn(t, "google-new", "holder@gmail.com", tc.verified)
			var taken *OAuthEmailAlreadyTakenError
			require.ErrorAs(t, err, &taken)
			var stored model.User
			require.NoError(t, db.First(&stored, holder.Id).Error)
			assert.Equal(t, holder.OidcId, stored.OidcId)
		})
	}
}

func TestGoogleSignInKeepsABannedAccountBanned(t *testing.T) {
	db := setupEmailLinkTestDB(t)
	banned := model.User{
		Username: "banned", Email: "banned@gmail.com", AffCode: "B1", AuthVersion: 1,
		Role: common.RoleCommonUser, Status: common.UserStatusDisabled,
	}
	require.NoError(t, db.Create(&banned).Error)
	user, err := googleSignIn(t, "google-b", "banned@gmail.com", true)
	require.NoError(t, err)
	assert.Equal(t, common.UserStatusDisabled, user.Status)
	var stored model.User
	require.NoError(t, db.First(&stored, banned.Id).Error)
	assert.Empty(t, stored.OidcId)
}

func performAdminUserRequest(t *testing.T, handler gin.HandlerFunc, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/user/", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("id", 9999)
	c.Set("role", common.RoleRootUser)
	c.Set("username", "root-operator")
	handler(c)
	return recorder
}

func TestAdminOpensAnAccountWithASchoolEmail(t *testing.T) {
	db := setupEmailLinkTestDB(t)
	previous := common.EmailDomainRestrictionEnabled
	common.EmailDomainRestrictionEnabled = true
	t.Cleanup(func() { common.EmailDomainRestrictionEnabled = previous })

	recorder := performAdminUserRequest(t, CreateUser,
		`{"username":"aic7_aa","password":"a-long-password","display_name":"Trần Văn A","email":"A@Truong.edu.vn","role":1}`)
	require.Contains(t, recorder.Body.String(), `"success":true`)
	var stored model.User
	require.NoError(t, db.Where("username = ?", "aic7_aa").First(&stored).Error)
	assert.Equal(t, "a@truong.edu.vn", stored.Email)
	assert.False(t, stored.EmailUnverified)

	recorder = performAdminUserRequest(t, CreateUser,
		`{"username":"aic8_bb","password":"a-long-password","email":"a@truong.edu.vn","role":1}`)
	assert.Contains(t, recorder.Body.String(), `"code":"email_taken"`)
	assert.Contains(t, recorder.Body.String(), fmt.Sprintf(`"user_id":%d`, stored.Id))
	require.ErrorIs(t, db.Where("username = ?", "aic8_bb").First(&model.User{}).Error, gorm.ErrRecordNotFound)

	recorder = performAdminUserRequest(t, CreateUser, `{"username":"aic9_cc","password":"a-long-password","email":"not an email","role":1}`)
	assert.Contains(t, recorder.Body.String(), `"success":false`)
}

func TestAdminAddsAnEmailToAnExistingAccount(t *testing.T) {
	db := setupEmailLinkTestDB(t)
	teacher := model.User{
		Username: "aic5_ee", DisplayName: "Cô E", AffCode: "E1", AuthVersion: 1, Group: "default", EmailUnverified: true,
		Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Quota: 700,
	}
	other := model.User{
		Username: "other", Email: "taken@gmail.com", AffCode: "O1", AuthVersion: 1,
		Role: common.RoleCommonUser, Status: common.UserStatusEnabled,
	}
	require.NoError(t, db.Create(&teacher).Error)
	require.NoError(t, db.Create(&other).Error)
	put := func(email string) string {
		return performAdminUserRequest(t, UpdateUser, fmt.Sprintf(
			`{"id":%d,"username":"aic5_ee","display_name":"Cô E","group":"default","remark":"AIC #5","email":%q}`, teacher.Id, email)).Body.String()
	}

	assert.Contains(t, put("taken@gmail.com"), fmt.Sprintf(`"user_id":%d`, other.Id))
	require.Contains(t, put("co.e@truong.edu.vn"), `"success":true`)
	require.Contains(t, put(""), `"success":true`)

	var stored model.User
	require.NoError(t, db.First(&stored, teacher.Id).Error)
	assert.Equal(t, "co.e@truong.edu.vn", stored.Email)
	assert.False(t, stored.EmailUnverified)
	assert.Equal(t, 700, stored.Quota)
	assert.Equal(t, common.UserStatusEnabled, stored.Status)
	assert.Equal(t, "AIC #5", stored.Remark)
}

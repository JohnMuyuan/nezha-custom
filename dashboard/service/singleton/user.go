package singleton

import (
	"fmt"
	"sync"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/pkg/utils"
	"gorm.io/gorm"
)

var (
	UserInfoMap         map[uint64]model.UserInfo
	AgentSecretToUserId map[string]uint64

	UserLock sync.RWMutex
)

func initUser() {
	ReloadUsersFromDB()
	model.ServerOwnerLookup = lookupServerOwner
}

// ReloadUsersFromDB refreshes UserInfoMap and AgentSecretToUserId atomically
// from SQLite so hot-synced standby credentials take effect without restart.
func ReloadUsersFromDB() {
	if DB == nil {
		return
	}
	var users []model.User
	DB.Find(&users)

	nextInfo := make(map[uint64]model.UserInfo, len(users)+1)
	nextSecret := make(map[string]uint64, len(users)+1)

	if Conf != nil {
		nextInfo[0] = model.UserInfo{
			Role:        model.RoleAdmin,
			AgentSecret: Conf.AgentSecretKey,
		}
		if Conf.AgentSecretKey != "" {
			nextSecret[Conf.AgentSecretKey] = 0
		}
	}

	for _, u := range users {
		if u.AgentSecret == "" {
			u.AgentSecret = utils.MustGenerateRandomString(model.DefaultAgentSecretLength)
			if err := DB.Save(&u).Error; err != nil {
				panic(fmt.Errorf("update of user %d failed: %v", u.ID, err))
			}
		}

		nextInfo[u.ID] = model.UserInfo{
			Role:        u.Role,
			Username:    u.Username,
			AgentSecret: u.AgentSecret,
		}
		nextSecret[u.AgentSecret] = u.ID
	}

	UserLock.Lock()
	UserInfoMap = nextInfo
	AgentSecretToUserId = nextSecret
	UserLock.Unlock()
}

// lookupServerOwner resolves Server.UserID into a display-ready owner
// record for model.Server.MarshalJSON. uid=0 is the legacy global agent
// secret (a pseudo-owner with no User row) and intentionally returns
// ok=false with no username; the frontend renders it as "Global". Other
// uids return ok=false when the user has been deleted, so the JSON still
// carries the bare id and the frontend can render an "Unknown (#<uid>)"
// placeholder. RLock is required because OnUserUpdate / OnUserDelete may
// mutate UserInfoMap concurrently with serialization.
func lookupServerOwner(uid uint64) (model.ServerOwnerInfo, bool) {
	if uid == 0 {
		return model.ServerOwnerInfo{}, false
	}
	UserLock.RLock()
	info, ok := UserInfoMap[uid]
	UserLock.RUnlock()
	if !ok {
		return model.ServerOwnerInfo{}, false
	}
	return model.ServerOwnerInfo{ID: uid, Username: info.Username}, true
}

func OnUserUpdate(u *model.User) {
	UserLock.Lock()
	defer UserLock.Unlock()

	if u == nil {
		return
	}

	UserInfoMap[u.ID] = model.UserInfo{
		Role:        u.Role,
		Username:    u.Username,
		AgentSecret: u.AgentSecret,
	}
	AgentSecretToUserId[u.AgentSecret] = u.ID
}

// WithResourceOwner serializes the ownership write with the deletion check.
// Only perform the database write here. Publishing to server or scheduler
// caches may acquire locks in the opposite order to UserLock.
func WithResourceOwner(uid uint64, write func() error) error {
	UserLock.RLock()
	defer UserLock.RUnlock()
	if _, ok := UserInfoMap[uid]; !ok {
		return fmt.Errorf("target user %d not found", uid)
	}
	return write()
}

func OnUserDelete(ids []uint64, errorFunc func(string, ...any) error) error {
	if len(ids) == 0 {
		return Localizer.ErrorT("user id not specified")
	}
	for _, id := range ids {
		if id == 0 {
			return Localizer.ErrorT("cannot delete reserved user")
		}
	}

	UserLock.Lock()
	defer UserLock.Unlock()

	// A pending transfer has already changed Server.UserID. Both endpoints
	// must survive until the agent verifies the move or it rolls back.
	var servers, tasks, pending int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Server{}).Where("user_id IN ?", ids).Count(&servers).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Cron{}).Where("user_id IN ?", ids).Count(&tasks).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.ServerTransfer{}).Where("status = ? AND (from_user_id IN ? OR to_user_id IN ?)",
			model.ServerTransferStatusPending, ids, ids).Count(&pending).Error; err != nil {
			return err
		}
		if servers != 0 || tasks != 0 || pending != 0 {
			return nil
		}
		return tx.Where("id IN ?", ids).Delete(&model.User{}).Error
	})
	if err != nil {
		return errorFunc("%v", err)
	}
	if servers != 0 || tasks != 0 || pending != 0 {
		return Localizer.ErrorT("Cannot delete users with %d servers, %d scheduled tasks and %d pending transfers. Transfer servers, resolve pending transfers and remove tasks first.", servers, tasks, pending)
	}
	for _, uid := range ids {
		if info, ok := UserInfoMap[uid]; ok {
			delete(AgentSecretToUserId, info.AgentSecret)
			delete(UserInfoMap, uid)
		}
	}
	return nil
}

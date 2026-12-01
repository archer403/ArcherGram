// Copyright (c) 2024-present,  Teamgram Studio (https://teamgram.io).
//  All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// Author: teamgramio (teamgram.io@gmail.com)
//

package mtproto

import (
	"time"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

func (m *ImmutableUser) Id() int64 {
	return m.User.Id
}

func (m *ImmutableUser) AccessHash() int64 {
	return m.User.AccessHash
}

func (m *ImmutableUser) FirstName() string {
	return m.User.FirstName
}

func (m *ImmutableUser) LastName() string {
	return m.User.LastName
}

func (m *ImmutableUser) SetFirstName(v string) {
	m.User.FirstName = v
}

func (m *ImmutableUser) SetLastName(v string) {
	m.User.LastName = v
}

func (m *ImmutableUser) Username() string {
	return m.User.Username
}

func (m *ImmutableUser) SetUsername(v string) {
	m.User.Username = v
}

func (m *ImmutableUser) Phone() string {
	return m.User.Phone
}

func (m *ImmutableUser) Deleted() bool {
	return m.User.Deleted
}

func (m *ImmutableUser) Restricted() bool {
	return m.User.Restricted
}

func (m *ImmutableUser) ProfilePhoto() *UserProfilePhoto {
	return MakeUserProfilePhotoByPhoto(m.User.ProfilePhoto)
}

func (m *ImmutableUser) Photo() *Photo {
	return m.User.ProfilePhoto
}

func (m *ImmutableUser) About() string {
	return m.User.About.GetValue()
}

func (m *ImmutableUser) SetAbout(v string) {
	m.User.About = MakeFlagsString(v)
}

func (m *ImmutableUser) IsBot() bool {
	return m.User.Bot != nil
}

func (m *ImmutableUser) BotChatHistory() bool {
	return m.User.Bot.GetBotChatHistory()
}

func (m *ImmutableUser) BotNochats() bool {
	return m.User.Bot.GetBotNochats()
}

func (m *ImmutableUser) BotInlineGeo() bool {
	return m.User.Bot.GetBotInlineGeo()
}

func (m *ImmutableUser) RestrictionReason() []*RestrictionReason {
	return m.User.RestrictionReason
}

func (m *ImmutableUser) BotInlinePlaceholder() *wrapperspb.StringValue {
	return m.User.Bot.GetBotInlinePlaceholder()
}

func (m *ImmutableUser) Verified() bool {
	return m.User.Verified
}

func (m *ImmutableUser) SetVerified(v bool) {
	m.User.Verified = v
}

func (m *ImmutableUser) Support() bool {
	return m.User.Support
}

func (m *ImmutableUser) Scam() bool {
	return m.User.Scam
}

func (m *ImmutableUser) Fake() bool {
	return m.User.Fake
}

func (m *ImmutableUser) BotInfoVersion() int32 {
	return m.User.Bot.GetBotInfoVersion()
}

func (m *ImmutableUser) BotAttachMenu() bool {
	return m.User.Bot.GetBotAttachMenu()
}

func (m *ImmutableUser) Premium() bool {
	if !m.User.Premium {
		return false
	} else {
		if m.User.PremiumExpireDate.GetValue() == 0 {
			return true
		} else {
			return time.Now().Unix() < m.User.PremiumExpireDate.GetValue()
		}
	}
}

func (m *ImmutableUser) AttachMenuEnabled() bool {
	return m.User.Bot.GetBotAttachMenu()
}

func (m *ImmutableUser) BotCanEdit() bool {
	return m.User.Bot.GetBotCanEdit()
}

// ArcherOwnerCheck - set by the ArcherGram bff: true for the owner (developer) accounts, that may edit
// system bots (creator 0) and the service notifications account 777000
var ArcherOwnerCheck func(userId int64) bool

// ArcherBadgeIcon - set by ArcherGram services (archerbadge): the badge / verification icon (a custom emoji id)
// shown before the name everywhere - chat list, chat header, profile - like bot_verification_icon in Telegram
var ArcherBadgeIcon func(userId int64) int64

// ArcherStoriesMaxId - set by the gifts service: the newest active story of a user (the ring around the avatar)
var ArcherStoriesMaxId func(userId int64) int32

func archerStoriesMax(m *ImmutableUser) *RecentStory {
	if ArcherStoriesMaxId != nil {
		if v := ArcherStoriesMaxId(m.Id()); v > 0 {
			return MakeTLRecentStory(&RecentStory{MaxId: MakeFlagsInt32(v)}).To_RecentStory()
		}
	}
	return m.StoriesMaxId_FLAGRECENTSTORY()
}

// ArcherPaidStars - set by archerpaid: the price of a message to a user in Stars (0 = free). The apps then ask
// users.getRequirementsToContact, which says whether the viewer has to pay (contacts write for free).
var ArcherPaidStars func(userId int64) int64

func archerPaidStars(userId int64) *wrapperspb.Int64Value {
	if ArcherPaidStars != nil {
		if v := ArcherPaidStars(userId); v > 0 {
			return wrapperspb.Int64(v)
		}
	}
	return nil
}

// ArcherFrozen - set by archerbadge: the account is frozen. Others see it as "Аккаунт заморожен" (the user himself
// keeps his name: ToSelfUser does not use these)
var ArcherFrozen func(userId int64) bool

const archerFrozenName = "Аккаунт заморожен"

func archerFirstName(m *ImmutableUser) *wrapperspb.StringValue {
	if ArcherFrozen != nil && ArcherFrozen(m.Id()) {
		return MakeFlagsString(archerFrozenName)
	}
	return MakeFlagsString(m.FirstName())
}

func archerLastName(m *ImmutableUser) *wrapperspb.StringValue {
	if ArcherFrozen != nil && ArcherFrozen(m.Id()) {
		return nil
	}
	return MakeFlagsString(m.LastName())
}

func archerBadgeIcon(userId int64) *wrapperspb.Int64Value {
	if ArcherBadgeIcon != nil {
		if v := ArcherBadgeIcon(userId); v != 0 {
			return wrapperspb.Int64(v)
		}
	}
	return nil
}

// ArcherCanEdit - bot_can_edit as seen by viewerId: like Telegram, only the bot's creator can edit it
func (m *ImmutableUser) ArcherCanEdit(viewerId int64) bool {
	if m.IsBot() && m.User.Bot != nil && m.User.Bot.Creator != 0 {
		return m.User.Bot.Creator == viewerId
	}
	if m.IsBot() || m.Id() == 777000 || m.User.Support { // ArcherGram: the owner also runs the Volunteer Support account
		return ArcherOwnerCheck != nil && ArcherOwnerCheck(viewerId)
	}
	return false
}

func (m *ImmutableUser) StoriesUnavailable() bool {
	return m.User.StoriesUnavailable
}

func (m *ImmutableUser) BotBusiness() bool {
	return m.User.Bot.GetBotBusiness()
}

func (m *ImmutableUser) BotHasMainApp() bool {
	return m.User.Bot.GetBotHasMainApp()
}

func (m *ImmutableUser) EmojiStatus() *EmojiStatus {
	return m.User.EmojiStatus
}

func (m *ImmutableUser) StoriesMaxId() *wrapperspb.Int32Value {
	return MakeFlagsInt32(m.User.StoriesMaxId)
}

func (m *ImmutableUser) StoriesMaxId_FLAGRECENTSTORY() *RecentStory {
	var (
		maxId *RecentStory
	)

	if m.User.StoriesMaxId > 0 {
		maxId = MakeTLRecentStory(&RecentStory{
			Live:  false,
			MaxId: MakeFlagsInt32(m.User.StoriesMaxId),
		}).To_RecentStory()
	}

	return maxId
}

func (m *ImmutableUser) Color() *PeerColor {
	return m.User.Color
}

func (m *ImmutableUser) ProfileColor() *PeerColor {
	return m.User.ProfileColor
}

func (m *ImmutableUser) Birthday() *Birthday {
	return FromBirthdayString(m.User.Birthday)
}

func (m *ImmutableUser) BotActiveUsers() *wrapperspb.Int32Value {
	return nil
}

func (m *ImmutableUser) Usernames() []*Username {
	return m.User.Usernames
}

func (m *ImmutableUser) CheckContact(cId int64) (bool, bool) {
	// TODO: sort.Search
	for _, c := range m.Contacts {
		if cId == c.ContactUserId {
			return true, c.MutualContact
		}
	}

	return false, false
}

func (m *ImmutableUser) GetContactData(cId int64) *ContactData {
	// TODO: sort.Search
	for _, c := range m.Contacts {
		if cId == c.ContactUserId {
			return c
		}
	}

	return nil
}

func (m *ImmutableUser) CheckReverseContact(cId int64) (bool, bool) {
	// TODO: sort.Search
	for _, c := range m.ReverseContacts {
		if cId == c.UserId {
			return true, c.MutualContact
		}
	}

	return false, false
}

func (m *ImmutableUser) GetReverseContactData(cId int64) *ContactData {
	// TODO: sort.Search
	for _, c := range m.ReverseContacts {
		if cId == c.UserId {
			return c
		}
	}

	return nil
}

func (m *ImmutableUser) CheckPrivacy(keyType int, id int64) bool {
	var (
		rules *PrivacyKeyRules
	)

	if m.Id() == id {
		return true
	}

	for _, v := range m.KeysPrivacyRules {
		if v.Key == int32(keyType) {
			rules = v
			break
		}
	}

	if rules == nil {
		return true
	}

	isContact, _ := m.CheckContact(id)
	allow := privacyIsAllow(rules.Rules, id, isContact)

	return allow
}

func (m *ImmutableUser) ToUnsafeUser(selfUser *ImmutableUser) *User {
	if m.Deleted() {
		return m.ToDeletedUser()
	}

	if m.Id() == selfUser.Id() {
		return m.ToSelfUser()
	}

	user := MakeTLUser(&User{
		Self:                         false,
		Contact:                      false,
		MutualContact:                false,
		Deleted:                      false,
		Bot:                          m.IsBot(),
		BotChatHistory:               m.BotChatHistory(),
		BotNochats:                   m.BotNochats(),
		Verified:                     m.Verified(),
		Restricted:                   m.Restricted(),
		Min:                          false,
		BotInlineGeo:                 m.BotInlineGeo(),
		Support:                      m.Support(),
		Scam:                         m.Scam(),
		ApplyMinPhoto:                false,
		Fake:                         m.Fake(),
		BotAttachMenu:                m.BotAttachMenu(),
		Premium:                      m.Premium(),
		AttachMenuEnabled:            m.AttachMenuEnabled(),
		BotCanEdit:                   m.ArcherCanEdit(selfUser.Id()),
		CloseFriend:                  false,
		StoriesHidden:                false,
		StoriesUnavailable:           m.StoriesUnavailable(),
		ContactRequirePremium:        false,
		BotBusiness:                  m.BotBusiness(),
		BotHasMainApp:                m.BotHasMainApp(),
		Id:                           m.Id(),
		AccessHash:                   MakeFlagsInt64(m.AccessHash()),
		FirstName:                    archerFirstName(m),
		LastName:                     archerLastName(m),
		Username:                     nil,
		Phone:                        nil,
		Photo:                        nil,
		Status:                       MakeUserStatus(m.LastSeenAt, true),
		BotInfoVersion:               MakeFlagsInt32(m.BotInfoVersion()),
		RestrictionReason:            m.RestrictionReason(),
		BotInlinePlaceholder:         m.BotInlinePlaceholder(),
		LangCode:                     nil,
		EmojiStatus:                  m.EmojiStatus(),
		BotVerificationIcon:          archerBadgeIcon(m.Id()),
		SendPaidMessagesStars: archerPaidStars(m.Id()),
		Usernames:                    nil,
		StoriesMaxId_FLAGINT32:       nil,
		StoriesMaxId_FLAGRECENTSTORY: archerStoriesMax(m),
		Color_FLAGPEERCOLOR:          m.Color(),
		Color:                        m.Color().GetColor(),
		Color_FLAGINT32:              m.Color().GetColor(),
		BackgroundEmojiId:            m.Color().GetBackgroundEmojiId(),
		ProfileColor:                 m.ProfileColor(),
		BotActiveUsers:               m.BotActiveUsers(),
	}).To_User()

	if len(m.Usernames()) > 1 {
		user.Username = nil
		user.Usernames = m.Usernames()
	} else {
		user.Username = MakeFlagsString(m.Username())
		user.Usernames = nil
	}

	if m.IsBot() {
		user.Photo = m.ProfilePhoto()
		user.Status = nil
		user.StoriesUnavailable = true
		return user
	}

	// contact
	contact := selfUser.GetContactData(m.Id())
	if contact != nil {
		user.Contact = true
		user.MutualContact = contact.MutualContact
		user.FirstName = contact.FirstName
		user.LastName = contact.LastName
		// user.Phone = contact.Phone
		user.CloseFriend = contact.CloseFriend
		user.StoriesHidden = contact.StoriesHidden
		user.StoriesMaxId_FLAGINT32 = m.StoriesMaxId()
		user.StoriesMaxId_FLAGRECENTSTORY = m.StoriesMaxId_FLAGRECENTSTORY()
	} else {
		// reverse contact
		reverseContact := m.GetReverseContactData(selfUser.Id())
		if reverseContact != nil {
			user.Contact = true
			user.MutualContact = reverseContact.MutualContact
			user.FirstName = reverseContact.FirstName
			user.LastName = reverseContact.LastName
			// user.Phone = reverseContact.Phone
			user.CloseFriend = reverseContact.CloseFriend
			user.StoriesHidden = reverseContact.StoriesHidden
		}
	}

	// phone
	if m.CheckPrivacy(PHONE_NUMBER, selfUser.Id()) {
		user.Phone = MakeFlagsString(m.Phone())
	}

	// photo
	if m.CheckPrivacy(PROFILE_PHOTO, selfUser.Id()) {
		user.Photo = m.ProfilePhoto()
	}

	// status
	allowTimestamp := selfUser.CheckPrivacy(STATUS_TIMESTAMP, m.Id())
	if allowTimestamp {
		allowTimestamp = m.CheckPrivacy(STATUS_TIMESTAMP, selfUser.Id())
	}
	user.Status = MakeUserStatus(m.LastSeenAt, allowTimestamp)

	//// TODO: check stories_unavailable
	// user.StoriesUnavailable = false

	return user
}

func (m *ImmutableUser) ToSelfUser() *User {
	user := MakeTLUser(&User{
		Self:                         true,
		Contact:                      true,
		MutualContact:                true,
		Deleted:                      false,
		Bot:                          m.IsBot(),
		BotChatHistory:               m.BotChatHistory(),
		BotNochats:                   m.BotNochats(),
		Verified:                     m.Verified(),
		Restricted:                   m.Restricted(),
		Min:                          false,
		BotInlineGeo:                 m.BotInlineGeo(),
		Support:                      m.Support(),
		Scam:                         m.Scam(),
		ApplyMinPhoto:                false,
		Fake:                         m.Fake(),
		BotAttachMenu:                m.BotAttachMenu(),
		Premium:                      m.Premium(),
		AttachMenuEnabled:            m.AttachMenuEnabled(),
		BotCanEdit:                   m.BotCanEdit(),
		CloseFriend:                  false,
		StoriesHidden:                false,
		StoriesUnavailable:           m.StoriesUnavailable(),
		ContactRequirePremium:        false,
		BotBusiness:                  m.BotBusiness(),
		BotHasMainApp:                m.BotHasMainApp(),
		Id:                           m.Id(),
		AccessHash:                   MakeFlagsInt64(m.AccessHash()),
		FirstName:                    MakeFlagsString(m.FirstName()),
		LastName:                     MakeFlagsString(m.LastName()),
		Username:                     nil,
		Phone:                        MakeFlagsString(m.Phone()),
		Photo:                        m.ProfilePhoto(),
		Status:                       MakeUserStatus(m.LastSeenAt, true),
		BotInfoVersion:               MakeFlagsInt32(m.BotInfoVersion()),
		RestrictionReason:            m.RestrictionReason(),
		BotInlinePlaceholder:         m.BotInlinePlaceholder(),
		LangCode:                     nil,
		EmojiStatus:                  m.EmojiStatus(),
		BotVerificationIcon:          archerBadgeIcon(m.Id()),
		SendPaidMessagesStars: archerPaidStars(m.Id()),
		Usernames:                    nil,
		StoriesMaxId_FLAGINT32:       m.StoriesMaxId(),
		StoriesMaxId_FLAGRECENTSTORY: archerStoriesMax(m),
		Color_FLAGPEERCOLOR:          m.Color(),
		Color:                        m.Color().GetColor(),
		Color_FLAGINT32:              m.Color().GetColor(),
		BackgroundEmojiId:            m.Color().GetBackgroundEmojiId(),
		ProfileColor:                 m.ProfileColor(),
		BotActiveUsers:               m.BotActiveUsers(),
	}).To_User()

	if m.IsBot() {
		user.Photo = m.ProfilePhoto()
		user.Status = nil
		user.StoriesUnavailable = true
	}

	if len(m.Usernames()) > 1 {
		user.Username = nil
		user.Usernames = m.Usernames()
	} else {
		user.Username = MakeFlagsString(m.Username())
		user.Usernames = nil
	}

	return user
}

func (m *ImmutableUser) ToDeletedUser() *User {
	return MakeTLUser(&User{
		Self:                         false,
		Contact:                      false,
		MutualContact:                false,
		Deleted:                      true,
		Bot:                          false,
		BotChatHistory:               false,
		BotNochats:                   false,
		Verified:                     false,
		Restricted:                   false,
		Min:                          false,
		BotInlineGeo:                 false,
		Support:                      false,
		Scam:                         false,
		ApplyMinPhoto:                false,
		Fake:                         false,
		BotAttachMenu:                false,
		Premium:                      false,
		AttachMenuEnabled:            false,
		BotCanEdit:                   false,
		CloseFriend:                  false,
		StoriesHidden:                false,
		StoriesUnavailable:           false,
		ContactRequirePremium:        false,
		BotBusiness:                  false,
		BotHasMainApp:                false,
		Id:                           m.Id(),
		AccessHash:                   MakeFlagsInt64(m.AccessHash()),
		FirstName:                    nil,
		LastName:                     nil,
		Username:                     nil,
		Phone:                        nil,
		Photo:                        nil,
		Status:                       nil,
		BotInfoVersion:               nil,
		RestrictionReason:            nil,
		BotInlinePlaceholder:         nil,
		LangCode:                     nil,
		EmojiStatus:                  nil,
		Usernames:                    nil,
		StoriesMaxId_FLAGINT32:       nil,
		StoriesMaxId_FLAGRECENTSTORY: nil,
		Color_FLAGPEERCOLOR:          nil,
		Color:                        nil,
		Color_FLAGINT32:              nil,
		BackgroundEmojiId:            nil,
		ProfileColor:                 nil,
		BotActiveUsers:               nil,
	}).To_User()
}

func (m *ImmutableUser) ToUser(selfUserId int64) *User {
	if m.Deleted() {
		return m.ToDeletedUser()
	}

	if m.Id() == selfUserId {
		return m.ToSelfUser()
	}

	user := MakeTLUser(&User{
		Self:                         false,
		Contact:                      false,
		MutualContact:                false,
		Deleted:                      false,
		Bot:                          m.IsBot(),
		BotChatHistory:               m.BotChatHistory(),
		BotNochats:                   m.BotNochats(),
		Verified:                     m.Verified(),
		Restricted:                   m.Restricted(),
		Min:                          false,
		BotInlineGeo:                 m.BotInlineGeo(),
		Support:                      m.Support(),
		Scam:                         m.Scam(),
		ApplyMinPhoto:                false,
		Fake:                         m.Fake(),
		BotAttachMenu:                m.BotAttachMenu(),
		Premium:                      m.Premium(),
		AttachMenuEnabled:            m.AttachMenuEnabled(),
		BotCanEdit:                   m.ArcherCanEdit(selfUserId),
		CloseFriend:                  false,
		StoriesHidden:                false,
		StoriesUnavailable:           m.StoriesUnavailable(),
		Id:                           m.Id(),
		ContactRequirePremium:        false,
		BotBusiness:                  m.BotBusiness(),
		BotHasMainApp:                m.BotHasMainApp(),
		AccessHash:                   MakeFlagsInt64(m.AccessHash()),
		FirstName:                    archerFirstName(m),
		LastName:                     archerLastName(m),
		Username:                     nil,
		Phone:                        nil,
		Photo:                        nil,
		Status:                       MakeUserStatus(m.LastSeenAt, false),
		BotInfoVersion:               MakeFlagsInt32(m.BotInfoVersion()),
		RestrictionReason:            m.RestrictionReason(),
		BotInlinePlaceholder:         m.BotInlinePlaceholder(),
		LangCode:                     nil,
		EmojiStatus:                  m.EmojiStatus(),
		BotVerificationIcon:          archerBadgeIcon(m.Id()),
		SendPaidMessagesStars: archerPaidStars(m.Id()),
		Usernames:                    nil,
		StoriesMaxId_FLAGINT32:       nil,
		StoriesMaxId_FLAGRECENTSTORY: archerStoriesMax(m),
		Color_FLAGPEERCOLOR:          m.Color(),
		Color:                        m.Color().GetColor(),
		Color_FLAGINT32:              m.Color().GetColor(),
		BackgroundEmojiId:            m.Color().GetBackgroundEmojiId(),
		ProfileColor:                 m.ProfileColor(),
		BotActiveUsers:               m.BotActiveUsers(),
	}).To_User()

	if len(m.Usernames()) > 1 {
		user.Username = nil
		user.Usernames = m.Usernames()
	} else {
		user.Username = MakeFlagsString(m.Username())
		user.Usernames = nil
	}

	if m.IsBot() {
		user.Photo = m.ProfilePhoto()
		user.Status = nil
		user.StoriesUnavailable = true
		return user
	}

	reverseContact := m.GetReverseContactData(selfUserId)
	if reverseContact != nil {
		user.Contact = true
		user.MutualContact = reverseContact.MutualContact
		user.FirstName = reverseContact.FirstName
		user.LastName = reverseContact.LastName
		// user.Phone = reverseContact.Phone
		user.CloseFriend = reverseContact.CloseFriend
		user.StoriesHidden = reverseContact.StoriesHidden
		user.StoriesMaxId_FLAGINT32 = m.StoriesMaxId()
		user.StoriesMaxId_FLAGRECENTSTORY = m.StoriesMaxId_FLAGRECENTSTORY()
	}

	// phone
	if m.CheckPrivacy(PHONE_NUMBER, selfUserId) {
		user.Phone = MakeFlagsString(m.Phone())
	}

	// photo
	if m.CheckPrivacy(PROFILE_PHOTO, selfUserId) {
		user.Photo = m.ProfilePhoto()
	}

	// TODO: check if we need to check privacy for status
	// status
	allowTimestamp := m.CheckPrivacy(STATUS_TIMESTAMP, selfUserId)
	user.Status = MakeUserStatus(m.LastSeenAt, allowTimestamp)

	// TODO: check stories_unavailable
	// user.StoriesUnavailable = false

	return user
}

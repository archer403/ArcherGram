// Copyright 2022 Teamgram Authors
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

package core

import (
	"time"

	"github.com/teamgram/proto/mtproto"
	"github.com/teamgram/teamgram-server/app/bff/configuration/apphook"
)

// HelpGetAppConfig61E3F854
// help.getAppConfig#61e3f854 hash:int = help.AppConfig;
func (c *ConfigurationCore) HelpGetAppConfig61E3F854(in *mtproto.TLHelpGetAppConfig61E3F854) (*mtproto.Help_AppConfig, error) {
	// ArcherGram: the Telegram client hides gifts unless the server says they are allowed
	b := func(k string, v bool) *mtproto.JSONObjectValue {
		val := mtproto.BoolFalse
		if v {
			val = mtproto.BoolTrue
		}
		return mtproto.MakeTLJsonObjectValue(&mtproto.JSONObjectValue{
			Key:   k,
			Value: mtproto.MakeTLJsonBool(&mtproto.JSONValue{Value_BOOL: val}).To_JSONValue(),
		}).To_JSONObjectValue()
	}
	n := func(k string, v float64) *mtproto.JSONObjectValue {
		return mtproto.MakeTLJsonObjectValue(&mtproto.JSONObjectValue{
			Key:   k,
			Value: mtproto.MakeTLJsonNumber(&mtproto.JSONValue{Value_FLOAT64: v}).To_JSONValue(),
		}).To_JSONObjectValue()
	}

	values := []*mtproto.JSONObjectValue{
				b("stargifts_blocked", false),
				b("stars_gifts_enabled", true),
				b("stars_purchase_blocked", false),
				n("stargifts_message_length_max", 255),
				n("stargifts_convert_period_max", 7776000),
				n("stargifts_pinned_to_top_limit", 6),
				n("inapp_update_check_delay", 600),
	}
	if apphook.AppConfigExtra != nil && c.MD != nil {
		for k, v := range apphook.AppConfigExtra(c.ctx, c.MD.UserId) {
			switch x := v.(type) {
			case string:
				values = append(values, mtproto.MakeTLJsonObjectValue(&mtproto.JSONObjectValue{
					Key:   k,
					Value: mtproto.MakeTLJsonString(&mtproto.JSONValue{Value_STRING: x}).To_JSONValue(),
				}).To_JSONObjectValue())
			case float64:
				values = append(values, n(k, x))
			}
		}
	}
	return mtproto.MakeTLHelpAppConfig(&mtproto.Help_AppConfig{
		Hash: int32(time.Now().Unix() / 3600), // changes hourly: the admin link inside is refreshed
		Config: mtproto.MakeTLJsonObject(&mtproto.JSONValue{
			Value_VECTORJSONOBJECTVALUE: values,
		}).To_JSONValue(),
	}).To_Help_AppConfig(), nil
}

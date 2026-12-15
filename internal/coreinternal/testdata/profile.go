// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package testdata

import (
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pprofile"
)

var (
	TestProfileStartTime      = time.Date(2020, 2, 11, 20, 26, 13, 789, time.UTC)
	TestProfileStartTimestamp = pcommon.NewTimestampFromTime(TestProfileStartTime)
)

func GenerateProfilesOneEmptyResourceProfiles() pprofile.Profiles {
	pd := pprofile.NewProfiles()
	pd.ResourceProfiles().AppendEmpty()
	return pd
}

func GenerateProfilesNoProfiles() pprofile.Profiles {
	pd := GenerateProfilesOneEmptyResourceProfiles()
	initResource1(pd.ResourceProfiles().At(0).Resource())
	return pd
}

func GenerateProfilesOneEmptyProfile() pprofile.Profiles {
	pd := GenerateProfilesNoProfiles()
	rs0 := pd.ResourceProfiles().At(0)
	rs0.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
	return pd
}

func GenerateProfilesOneProfile() pprofile.Profiles {
	pd := GenerateProfilesOneEmptyProfile()
	fillProfileOne(pd.Dictionary(), pd.ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles().At(0))
	return pd
}

func GenerateProfilesTwoProfilesSameResource() pprofile.Profiles {
	pd := GenerateProfilesOneEmptyProfile()
	profiles := pd.ResourceProfiles().At(0).ScopeProfiles().At(0).Profiles()
	fillProfileOne(pd.Dictionary(), profiles.At(0))
	fillProfileTwo(pd.Dictionary(), profiles.AppendEmpty())
	return pd
}

func fillProfileOne(dic pprofile.ProfilesDictionary, profile pprofile.Profile) {
	profile.SetTime(TestProfileStartTimestamp)
	profile.SetProfileID([16]byte{0x01, 0x02, 0x03, 0x04})

	appendAttribute(dic, profile, "app").Value().SetStr("server")
	appendAttribute(dic, profile, "instance_num").Value().SetInt(1)
}

func fillProfileTwo(dic pprofile.ProfilesDictionary, profile pprofile.Profile) {
	profile.SetTime(TestProfileStartTimestamp)
	profile.SetProfileID([16]byte{0x05, 0x06, 0x07, 0x08})

	appendAttribute(dic, profile, "customer").Value().SetStr("acme")
	appendAttribute(dic, profile, "env").Value().SetStr("dev")
}

// appendAttribute adds an attribute with the given key to the dictionary and
// references it from the profile. The caller sets the attribute value.
func appendAttribute(dic pprofile.ProfilesDictionary, profile pprofile.Profile, key string) pprofile.KeyValueAndUnit {
	// Index 0 of every dictionary table must hold the zero value.
	if dic.StringTable().Len() == 0 {
		dic.StringTable().Append("")
	}
	if dic.AttributeTable().Len() == 0 {
		dic.AttributeTable().AppendEmpty()
	}

	profile.AttributeIndices().Append(int32(dic.AttributeTable().Len()))
	a := dic.AttributeTable().AppendEmpty()
	a.SetKeyStrindex(int32(dic.StringTable().Len()))
	dic.StringTable().Append(key)
	return a
}

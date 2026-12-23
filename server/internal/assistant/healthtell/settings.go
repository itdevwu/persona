package healthtell

import "context"

type healthChatSettingStore interface {
	PutSetting(context.Context, string, any) error
}

// putHealthChatSetting keeps the two host-owned conversation pointers on the narrow allowed path after CLAIMED.
func putHealthChatSetting(ctx context.Context, st healthChatSettingStore, key string, value any) error {
	if writer, ok := st.(interface {
		PutHealthHostChatSetting(context.Context, string, any) error
	}); ok {
		return writer.PutHealthHostChatSetting(ctx, key, value)
	}
	return st.PutSetting(ctx, key, value)
}

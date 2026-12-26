package scheduler

import "sync"

type OpenAIAutoResetNotifier interface{ Notify(int64) }

var autoResetNotifier struct {
	sync.RWMutex
	notifier OpenAIAutoResetNotifier
}

func SetOpenAIAutoResetNotifier(notifier OpenAIAutoResetNotifier) {
	autoResetNotifier.Lock()
	autoResetNotifier.notifier = notifier
	autoResetNotifier.Unlock()
}
func ClearOpenAIAutoResetNotifier(notifier OpenAIAutoResetNotifier) {
	autoResetNotifier.Lock()
	if autoResetNotifier.notifier == notifier {
		autoResetNotifier.notifier = nil
	}
	autoResetNotifier.Unlock()
}
func NotifyOpenAIAutoReset(accountID int64) {
	autoResetNotifier.RLock()
	notifier := autoResetNotifier.notifier
	autoResetNotifier.RUnlock()
	if notifier != nil {
		notifier.Notify(accountID)
	}
}

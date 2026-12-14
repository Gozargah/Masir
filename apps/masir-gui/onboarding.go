package main

const onboardingStepCount = 2

// Files from an older installation imply completion only if there is no
// explicit decision. A normal quit and automatic CLI installation both
// create files even when the user hasn't finished the walkthrough.
func (a *app) initFirstRunState() {
	hasSettings := fileExists(a.guiSettingsFile)
	a.onboardingDone = hasSettings || fileExists(a.heightFile) || fileExists(a.cliFile)
	a.starPromptUpgrade = a.onboardingDone
	a.loadGUISettings()
	if !hasSettings {
		a.saveGUISettings()
	}
}

func (a *app) startOnboardingDemo() {
	if !a.onboardingDemo {
		a.onboardingDemo = true
		a.onboardingSavedDone = a.onboardingDone
		a.onboardingSavedStep = a.onboardingStep
	}
	a.onboardingDone = false
	a.onboardingStep = 0
	a.openPage(onboardingPath)
}

func (a *app) enterOnboarding() {
	a.refreshServiceState()
	a.async(func() {
		shown := noticeShown()
		a.postUI(func() { a.onboardingNoticeWasOn = shown })
	})
}

// openInitialOnboarding starts the panel directly on onboarding at rest so opening on
// first launch never flashes the main page or jumps height on frame 1. onboardingStep
// stays intact across reopen so closing the popover to follow a link resumes where left.
func (a *app) openInitialOnboarding() {
	a.router.Push(string(onboardingPath))
	a.path = onboardingPath
	a.lastSub = onboardingPath
	a.motion.page = spring{x: 1, target: 1}
	a.warmed[onboardingPath] = true
	a.holdPage = false
	a.pinMotion = false
	a.enterOnboarding()
}

// markAnalyticsIfEnabled records the analytics notice only while analytics remains
// enabled; never mark when the user opted out before the daemon connected.
func (a *app) markAnalyticsIfEnabled() {
	if a.analyticsOn() && !a.onboardingNoticeWasOn {
		a.markAnalyticsNotice()
	}
}

func (a *app) onboardingNext() {
	if a.onboardingStep < onboardingStepCount-1 {
		a.onboardingStep++
		a.saveGUISettings()
		a.refreshUI()
		return
	}
	a.finishOnboarding(len(a.subscriptions.servers) == 0)
}

func (a *app) onboardingBack() {
	if a.onboardingStep > 0 {
		a.onboardingStep--
		a.saveGUISettings()
		a.refreshUI()
	}
}

func (a *app) skipOnboarding() {
	a.finishOnboarding(false)
}

func (a *app) finishOnboarding(openAddSub bool) {
	if a.onboardingStep == onboardingStepCount-1 {
		a.markAnalyticsIfEnabled()
	}
	a.onboardingDone = true
	a.onboardingStep = 0
	a.saveGUISettings()

	if openAddSub {
		a.router.Replace(string(addSubscriptionPath))
		a.syncPage()
		a.requestHeight()
		a.refreshUI()
		return
	}
	if a.router.CanGoBack() {
		a.goBack()
		return
	}
	a.resetRouter()
	a.requestHeight()
	a.refreshUI()
}

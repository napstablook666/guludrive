package com.guludrive.android

import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.core.app.ActivityScenario
import androidx.test.espresso.Espresso.onView
import androidx.test.espresso.assertion.ViewAssertions.matches
import androidx.test.espresso.matcher.ViewMatchers.isDisplayed
import androidx.test.espresso.matcher.ViewMatchers.withText
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class LaunchTest {
    @Test fun launchesIntoServiceConnectionScreen() {
        ActivityScenario.launch(MainActivity::class.java).use {
            onView(withText("GulUDrive")).check(matches(isDisplayed()))
            onView(withText("连接并登录")).check(matches(isDisplayed()))
        }
    }
}

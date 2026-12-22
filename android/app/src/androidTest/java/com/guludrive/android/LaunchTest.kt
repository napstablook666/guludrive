package com.guludrive.android

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithText
import org.junit.Rule
import org.junit.Test

class LaunchTest {
    @get:Rule
    val composeRule = createAndroidComposeRule<MainActivity>()

    @Test
    fun connectionScreenUsesComposeSemantics() {
        composeRule.onNodeWithText("GulUDrive").assertIsDisplayed()
        composeRule.onNodeWithText("连接并登录").assertIsDisplayed()
        composeRule.onNodeWithText("服务地址").assertIsDisplayed()
    }
}

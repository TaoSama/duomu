package io.github.taosama.duomu.ui

import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.res.stringResource
import io.github.taosama.duomu.R
import java.io.IOException
import java.security.GeneralSecurityException
import kotlinx.coroutines.launch

@Composable
internal fun UnpairDialog(onUnpair: suspend (Boolean) -> Unit, onClose: () -> Unit) {
    var localOnly by remember { mutableStateOf(false) }
    var busy by remember { mutableStateOf(false) }
    var message by remember { mutableIntStateOf(R.string.companion_unpair_prompt) }
    val scope = rememberCoroutineScope()
    AlertDialog(
        onDismissRequest = { if (!busy) onClose() },
        containerColor = duomuColors.bg,
        shape = CompanionControlShape,
        title = { Text(stringResource(R.string.companion_unpair)) },
        text = { Text(stringResource(message)) },
        confirmButton = {
            val label = when {
                busy -> R.string.companion_unpair_busy
                localOnly -> R.string.companion_unpair_local
                else -> R.string.companion_unpair
            }
            CompanionButton(
                text = stringResource(label),
                primary = true,
                destructive = true,
                onClick = {
                    busy = true
                    scope.launch {
                        try {
                            onUnpair(localOnly)
                            onClose()
                        } catch (_: IOException) {
                            message = if (localOnly) {
                                R.string.companion_unpair_failed
                            } else {
                                localOnly = true
                                R.string.companion_unpair_unavailable
                            }
                        } catch (_: GeneralSecurityException) {
                            message = R.string.companion_unpair_failed
                        } finally {
                            busy = false
                        }
                    }
                },
                enabled = !busy,
            )
        },
        dismissButton = {
            CompanionButton(
                text = stringResource(R.string.companion_cancel),
                onClick = onClose,
                enabled = !busy,
            )
        },
    )
}

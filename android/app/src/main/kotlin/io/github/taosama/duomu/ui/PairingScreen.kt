package io.github.taosama.duomu.ui

import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.parsePairingLink
import java.io.IOException
import java.security.GeneralSecurityException
import kotlinx.coroutines.launch

@Composable
internal fun PairingScreen(
    message: String?,
    defaultName: String,
    onPair: suspend (String, String, String) -> Unit,
    modifier: Modifier = Modifier,
) {
    var address by remember { mutableStateOf("") }
    var deviceName by rememberSaveable { mutableStateOf(defaultName) }
    var busy by remember { mutableStateOf(false) }
    var error by remember { mutableStateOf<Int?>(null) }
    val scope = rememberCoroutineScope()
    val focus = LocalFocusManager.current

    val colors = MaterialTheme.colorScheme
    Column(
        modifier.imePadding().verticalScroll(rememberScrollState())
            .padding(horizontal = PagePadding, vertical = 32.dp),
        verticalArrangement = Arrangement.spacedBy(14.dp),
    ) {
        PairingHeader(defaultName, repairing = message != null)
        message?.let { PairingMessage(it) }
        PairingField(
            value = address,
            onValueChange = { address = it },
            label = R.string.companion_pair_address,
            enabled = !busy,
            textStyle = MaterialTheme.typography.bodyLarge.copy(fontFamily = FontFamily.Monospace),
            keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri, imeAction = ImeAction.Next),
        )
        PairingField(
            value = deviceName,
            onValueChange = { deviceName = it },
            label = R.string.companion_pair_name,
            enabled = !busy,
            keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
        )
        error?.let { PairingMessage(stringResource(it)) }
        Button(
            onClick = {
                busy = true
                error = null
                focus.clearFocus()
                scope.launch {
                    try {
                        val (origin, code) = parsePairingLink(address)
                        onPair(origin, code, deviceName.trim())
                        address = ""
                    } catch (_: IllegalArgumentException) {
                        error = R.string.companion_pair_address_invalid
                    } catch (failure: HubHttpException) {
                        error = if (failure.status in 400..499) {
                            R.string.companion_pair_rejected
                        } else {
                            R.string.companion_pair_unavailable
                        }
                    } catch (_: IOException) {
                        error = R.string.companion_pair_unavailable
                    } catch (_: GeneralSecurityException) {
                        error = R.string.companion_pair_failed
                    } finally {
                        busy = false
                    }
                }
            },
            enabled = !busy && address.isNotBlank() && deviceName.isNotBlank(),
            modifier = Modifier.fillMaxWidth().heightIn(min = 48.dp),
            shape = CompanionControlShape,
            colors = ButtonDefaults.buttonColors(
                disabledContainerColor = colors.surfaceContainerHighest,
                disabledContentColor = colors.onSurfaceVariant,
            ),
        ) {
            Row(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                if (busy) {
                    CircularProgressIndicator(Modifier.size(16.dp), color = colors.onSurfaceVariant, strokeWidth = 2.dp)
                }
                Text(stringResource(if (busy) R.string.companion_pair_busy else R.string.companion_pair_submit))
            }
        }
    }
}

@Composable
private fun PairingHeader(name: String, repairing: Boolean) {
    Column(
        Modifier.padding(bottom = 10.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Row(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(bottom = 8.dp),
        ) {
            CollieMark(Modifier.size(36.dp))
            Text(name, style = MaterialTheme.typography.titleSmall)
        }
        Text(
            stringResource(if (repairing) R.string.companion_repair_title else R.string.companion_pair_title),
            modifier = Modifier.semantics { heading() },
            style = MaterialTheme.typography.headlineMedium,
        )
        Text(
            stringResource(R.string.companion_pair_help),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun PairingField(
    value: String,
    onValueChange: (String) -> Unit,
    @StringRes label: Int,
    enabled: Boolean,
    keyboardOptions: KeyboardOptions,
    textStyle: TextStyle = MaterialTheme.typography.bodyLarge,
) {
    val colors = MaterialTheme.colorScheme
    OutlinedTextField(
        value = value,
        onValueChange = onValueChange,
        label = { Text(stringResource(label)) },
        modifier = Modifier.fillMaxWidth(),
        enabled = enabled,
        singleLine = true,
        textStyle = textStyle,
        keyboardOptions = keyboardOptions,
        shape = CompanionControlShape,
        colors = OutlinedTextFieldDefaults.colors(
            focusedContainerColor = colors.surface,
            unfocusedContainerColor = colors.surfaceContainerLow,
            disabledContainerColor = colors.surfaceContainerLow,
            unfocusedBorderColor = colors.outline,
            disabledBorderColor = colors.outlineVariant,
        ),
    )
}

@Composable
private fun PairingMessage(text: String) {
    Text(
        text,
        modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
        color = duomuColors.attn,
        style = MaterialTheme.typography.bodyMedium,
    )
}

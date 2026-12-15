package io.github.taosama.duomu.ui

import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.OutlinedTextFieldDefaults
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import io.github.taosama.duomu.R
import io.github.taosama.duomu.sync.DecisionPhase

internal data class ChoiceConfirmation(
    val id: String,
    val title: String,
    val option: String,
    val delegated: Boolean = false,
)

internal data class ReplySheetTarget(val id: String, val summary: String)

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun ChoiceConfirmationDialog(
    selection: ChoiceConfirmation,
    onDismiss: () -> Unit,
    onConfirm: () -> Unit,
) {
    Dialog(onDismissRequest = onDismiss, properties = DialogProperties(usePlatformDefaultWidth = false)) {
        Box(
            Modifier.fillMaxSize().windowInsetsPadding(WindowInsets.safeDrawing).padding(horizontal = 16.dp, vertical = 20.dp),
            contentAlignment = Alignment.BottomCenter,
        ) {
            Box(
                Modifier.matchParentSize().clickable(
                    interactionSource = null,
                    indication = null,
                    onClick = onDismiss,
                ).clearAndSetSemantics {},
            )
            Surface(
                modifier = Modifier.widthIn(max = 480.dp).fillMaxWidth(),
                shape = CompanionControlShape,
                color = duomuColors.bg,
                border = BorderStroke(1.dp, duomuColors.line2),
            ) {
                Column(
                    Modifier.verticalScroll(rememberScrollState()).padding(16.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Text(
                        stringResource(R.string.home_confirm_choice),
                        Modifier.semantics { heading() },
                        style = MaterialTheme.typography.titleMedium,
                    )
                    Text(
                        if (selection.delegated) {
                            stringResource(R.string.home_confirm_delegate_description, selection.title)
                        } else {
                            stringResource(R.string.home_confirm_choice_description, selection.title, selection.option)
                        },
                        style = MaterialTheme.typography.bodyMedium,
                        color = duomuColors.fg3,
                    )
                    FlowRow(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End),
                    ) {
                        CompanionButton(stringResource(R.string.companion_cancel), onDismiss)
                        CompanionButton(stringResource(R.string.home_confirm_submit), onConfirm, primary = true)
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun WriteReplySheet(
    summary: String,
    draft: String,
    phase: DecisionPhase?,
    busy: Boolean,
    errorRes: Int?,
    onDraftChange: (String) -> Unit,
    onDismiss: () -> Unit,
    onSend: () -> Unit,
) {
    val colors = duomuColors
    val focusRequester = remember { FocusRequester() }
    LaunchedEffect(Unit) { focusRequester.requestFocus() }
    val sendLabel = when {
        phase == DecisionPhase.SUBMITTING -> stringResource(R.string.home_submitting)
        phase == DecisionPhase.CHECKING || busy -> stringResource(R.string.home_checking)
        else -> stringResource(R.string.home_reply_send)
    }
    Dialog(
        onDismissRequest = onDismiss,
        properties = DialogProperties(
            usePlatformDefaultWidth = false,
            dismissOnBackPress = !busy,
            dismissOnClickOutside = !busy,
        ),
    ) {
        Box(
            Modifier.fillMaxSize().windowInsetsPadding(WindowInsets.safeDrawing).imePadding(),
            contentAlignment = Alignment.BottomCenter,
        ) {
            Box(
                Modifier.matchParentSize().clickable(
                    interactionSource = null,
                    indication = null,
                    enabled = !busy,
                    onClick = onDismiss,
                ).clearAndSetSemantics {},
            )
            Surface(
                modifier = Modifier.widthIn(max = 520.dp).fillMaxWidth(),
                shape = RoundedCornerShape(topStart = 16.dp, topEnd = 16.dp),
                color = colors.bg,
                border = BorderStroke(1.dp, colors.line),
            ) {
                Column(
                    Modifier.verticalScroll(rememberScrollState()).padding(start = 16.dp, end = 16.dp, top = 8.dp, bottom = 14.dp),
                    verticalArrangement = Arrangement.spacedBy(8.dp),
                ) {
                    Box(
                        Modifier.align(Alignment.CenterHorizontally)
                            .padding(top = 4.dp, bottom = 4.dp)
                            .size(width = 32.dp, height = 4.dp)
                            .clip(CircleShape)
                            .background(colors.line2),
                    )
                    Text(
                        stringResource(R.string.home_brand),
                        style = MaterialTheme.typography.labelMedium,
                        color = colors.fg3,
                    )
                    Row(
                        Modifier.fillMaxWidth().height(IntrinsicSize.Min),
                        horizontalArrangement = Arrangement.spacedBy(10.dp),
                    ) {
                        Box(Modifier.width(3.dp).fillMaxHeight().background(colors.line2, CircleShape))
                        Text(
                            summary,
                            Modifier.weight(1f),
                            style = MaterialTheme.typography.bodyMedium,
                            color = colors.fg2,
                            maxLines = 4,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    OutlinedTextField(
                        value = draft,
                        onValueChange = onDraftChange,
                        modifier = Modifier.fillMaxWidth().heightIn(min = 88.dp).focusRequester(focusRequester),
                        placeholder = {
                            Text(
                                stringResource(R.string.home_reply_placeholder),
                                style = MaterialTheme.typography.bodyMedium,
                                color = colors.fg4,
                            )
                        },
                        textStyle = MaterialTheme.typography.bodyMedium.copy(color = colors.fg),
                        shape = CompanionControlShape,
                        colors = OutlinedTextFieldDefaults.colors(
                            focusedBorderColor = colors.fg,
                            unfocusedBorderColor = colors.fg,
                            focusedContainerColor = colors.bg,
                            unfocusedContainerColor = colors.bg,
                            cursorColor = colors.fg,
                        ),
                        minLines = 3,
                        maxLines = 6,
                    )
                    if (errorRes != null) {
                        Text(
                            stringResource(errorRes),
                            Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                            style = MaterialTheme.typography.bodySmall,
                            color = colors.attn,
                        )
                    }
                    FlowRow(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.End),
                    ) {
                        CompanionButton(
                            stringResource(R.string.companion_cancel),
                            onDismiss,
                            enabled = !busy,
                        )
                        CompanionButton(
                            sendLabel,
                            onSend,
                            modifier = Modifier.semantics { liveRegion = LiveRegionMode.Polite },
                            primary = true,
                            enabled = !busy && draft.isNotBlank(),
                        )
                    }
                }
            }
        }
    }
}

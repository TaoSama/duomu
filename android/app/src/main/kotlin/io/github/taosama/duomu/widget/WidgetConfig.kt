package io.github.taosama.duomu.widget

import android.content.Context
import androidx.annotation.StringRes
import androidx.datastore.core.DataStore
import androidx.datastore.core.handlers.ReplaceFileCorruptionHandler
import androidx.datastore.preferences.core.MutablePreferences
import androidx.datastore.preferences.core.PreferenceDataStoreFactory
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.emptyPreferences
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.core.stringSetPreferencesKey
import io.github.taosama.duomu.R
import java.io.File
import java.security.MessageDigest
import java.util.HexFormat
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map

internal enum class WidgetCategory(@get:StringRes val label: Int, @get:StringRes val shortLabel: Int = label) {
    DECISIONS(R.string.mailbox_pending_short, R.string.mailbox_pending_narrow),
    WORK(R.string.mailbox_work),
    INBOX(R.string.mailbox_inbox, R.string.mailbox_inbox_short),
    NODES(R.string.mailbox_computers),
}

enum class WidgetModule(@get:StringRes val label: Int, @get:StringRes val description: Int) {
    PENDING(R.string.mailbox_pending, R.string.mailbox_pending_description),
    BLOCKED(R.string.mailbox_session_confirmation, R.string.mailbox_blocked_description),
    TASKS(R.string.mailbox_active_work, R.string.mailbox_tasks_description),
    LEADER(R.string.mailbox_workflow, R.string.mailbox_leader_description),
    INBOX(R.string.mailbox_inbox, R.string.mailbox_inbox_description),
    COMPLETED(R.string.mailbox_completed, R.string.mailbox_completed_description),
    NODES(R.string.mailbox_computers, R.string.mailbox_nodes_description),
    TIMERS(R.string.mailbox_timers, R.string.mailbox_timers_description),
    ;

    internal val category: WidgetCategory
        get() = when (this) {
            PENDING, BLOCKED -> WidgetCategory.DECISIONS
            TASKS, LEADER, COMPLETED -> WidgetCategory.WORK
            INBOX -> WidgetCategory.INBOX
            NODES, TIMERS -> WidgetCategory.NODES
        }
}

enum class WidgetDensity(@get:StringRes val label: Int) {
    COMPACT(R.string.mailbox_density_compact),
    COMFORTABLE(R.string.mailbox_density_comfortable),
}

enum class WidgetFilterType(@get:StringRes val label: Int) {
    ALL(R.string.mailbox_filter_all),
    PENDING(R.string.mailbox_filter_pending),
    TASK(R.string.mailbox_filter_task),
    MACHINE(R.string.mailbox_filter_computer),
}

data class WidgetFilter(val type: WidgetFilterType = WidgetFilterType.ALL, val value: String = "") {
    internal fun accepts(
        module: WidgetModule,
        scope: String?,
        taskPath: String = "",
        machineId: String = "",
    ): Boolean = when (type) {
        WidgetFilterType.ALL -> true
        WidgetFilterType.PENDING -> module == WidgetModule.PENDING
        WidgetFilterType.TASK -> matches(scope, taskPath)
        WidgetFilterType.MACHINE -> matches(scope, machineId)
    }

    internal fun matches(scope: String?, target: String): Boolean =
        scope != null && target.isNotBlank() && value == fingerprint(scope, target)

    companion object {
        internal fun bound(type: WidgetFilterType, scope: String, target: String) =
            WidgetFilter(type, fingerprint(scope, target))

        // A saved filter keeps its instance preference without retaining a private task path.
        private fun fingerprint(scope: String, target: String): String =
            MessageDigest.getInstance("SHA-256")
                .digest("$scope\u0000$target".toByteArray())
                .let { HexFormat.of().formatHex(it) }
    }
}

data class WidgetConfig(
    val modules: Set<WidgetModule> = WidgetModule.entries.toSet(),
    val filter: WidgetFilter = WidgetFilter(),
    val density: WidgetDensity = WidgetDensity.COMPACT,
    val quickAcknowledge: Boolean = true,
    internal val categoryName: String = WidgetCategory.DECISIONS.name,
) {
    internal val categories: List<WidgetCategory>
        get() = WidgetCategory.entries.filter { category ->
            modules.any { module ->
                module.category == category &&
                    (filter.type != WidgetFilterType.PENDING || module == WidgetModule.PENDING)
            }
        }

    internal val category: WidgetCategory?
        get() = categories.firstOrNull { it.name == categoryName } ?: categories.firstOrNull()
}

class WidgetConfigStore internal constructor(private val preferences: DataStore<Preferences>) {
    constructor(context: Context) : this(storage(context))

    fun observe(appWidgetId: Int): Flow<WidgetConfig> = preferences.data
        .map { it.config(appWidgetId) }
        .distinctUntilChanged()

    suspend fun read(appWidgetId: Int): WidgetConfig = observe(appWidgetId).first()

    internal suspend fun save(appWidgetId: Int, config: WidgetConfig) {
        require(config.modules.isNotEmpty())
        require(config.filter.type != WidgetFilterType.PENDING || WidgetModule.PENDING in config.modules)
        require(config.filter.type !in BOUND_FILTERS || config.filter.value.isNotEmpty())
        preferences.edit { it.write(appWidgetId, config) }
    }

    internal suspend fun select(appWidgetId: Int, category: WidgetCategory) {
        preferences.edit { values ->
            if (category in values.config(appWidgetId).categories) {
                values[categoryKey(appWidgetId)] = category.name
            }
        }
    }

    internal suspend fun remove(appWidgetId: Int) {
        preferences.edit { it.removeInstance(appWidgetId) }
    }

    internal suspend fun restore(ids: Map<Int, Int>) {
        preferences.edit { values ->
            val before = values.toPreferences()
            ids.keys.forEach { values.removeInstance(it) }
            ids.forEach { (old, new) ->
                if (before.asMap().keys.any { it.name.startsWith(prefix(old)) }) {
                    values.write(new, before.config(old))
                }
            }
        }
    }

    private fun Preferences.config(id: Int) = WidgetConfig(
        modules = this[modulesKey(id)]?.mapNotNull { key ->
            WidgetModule.entries.firstOrNull { it.name == key }
        }?.toSet()?.takeIf { it.isNotEmpty() } ?: WidgetModule.entries.toSet(),
        filter = WidgetFilter(
            type = WidgetFilterType.entries.firstOrNull { it.name == this[filterKey(id)] }
                ?: WidgetFilterType.ALL,
            value = this[filterValueKey(id)].orEmpty(),
        ),
        density = WidgetDensity.entries.firstOrNull { it.name == this[densityKey(id)] }
            ?: WidgetDensity.COMPACT,
        quickAcknowledge = this[quickKey(id)] ?: true,
        categoryName = this[categoryKey(id)] ?: WidgetCategory.DECISIONS.name,
    )

    private fun MutablePreferences.write(id: Int, config: WidgetConfig) {
        this[modulesKey(id)] = config.modules.mapTo(mutableSetOf()) { it.name }
        this[filterKey(id)] = config.filter.type.name
        this[filterValueKey(id)] = config.filter.value
        this[densityKey(id)] = config.density.name
        this[quickKey(id)] = config.quickAcknowledge
        this[categoryKey(id)] = config.categoryName
    }

    private fun MutablePreferences.removeInstance(id: Int) {
        asMap().keys.filter { it.name.startsWith(prefix(id)) }.forEach { remove(it) }
    }

    private companion object {
        val BOUND_FILTERS = setOf(WidgetFilterType.TASK, WidgetFilterType.MACHINE)
        private var instance: DataStore<Preferences>? = null

        @Synchronized
        fun storage(context: Context): DataStore<Preferences> {
            val app = context.applicationContext
            return instance ?: PreferenceDataStoreFactory.create(
                corruptionHandler = ReplaceFileCorruptionHandler { emptyPreferences() },
                produceFile = { File(app.noBackupFilesDir, "mailbox.preferences_pb") },
            ).also { instance = it }
        }

        fun prefix(id: Int) = "widget.$id."
        fun modulesKey(id: Int) = stringSetPreferencesKey("${prefix(id)}modules")
        fun filterKey(id: Int) = stringPreferencesKey("${prefix(id)}filter")
        fun filterValueKey(id: Int) = stringPreferencesKey("${prefix(id)}target")
        fun densityKey(id: Int) = stringPreferencesKey("${prefix(id)}density")
        fun quickKey(id: Int) = booleanPreferencesKey("${prefix(id)}quick")
        fun categoryKey(id: Int) = stringPreferencesKey("${prefix(id)}category")
    }
}

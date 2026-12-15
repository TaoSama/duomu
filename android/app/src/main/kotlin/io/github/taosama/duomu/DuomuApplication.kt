package io.github.taosama.duomu

import android.app.Application
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import io.github.taosama.duomu.sync.CompanionRuntime
import io.github.taosama.duomu.update.AppUpdateController

class DuomuApplication : Application(), DefaultLifecycleObserver {
    lateinit var runtime: CompanionRuntime
        private set
    internal lateinit var updates: AppUpdateController
        private set

    override fun onCreate() {
        super<Application>.onCreate()
        runtime = CompanionRuntime(this)
        updates = AppUpdateController.create(this)
        ProcessLifecycleOwner.get().lifecycle.addObserver(this)
    }

    override fun onStart(owner: LifecycleOwner) {
        runtime.setForeground(true)
        updates.setForeground(true)
    }

    override fun onStop(owner: LifecycleOwner) {
        runtime.setForeground(false)
        updates.setForeground(false)
    }
}

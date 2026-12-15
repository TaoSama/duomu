pluginManagement {
    resolutionStrategy {
        eachPlugin {
            val version = requested.version
            if (requested.id.id == "org.jetbrains.kotlin.plugin.compose" && version != null) {
                useModule("org.jetbrains.kotlin:compose-compiler-gradle-plugin:$version")
            }
        }
    }
    repositories {
        google {
            content { excludeGroupByRegex("org[.]jetbrains[.]kotlin([.].*)?") }
        }
        mavenCentral()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.PREFER_SETTINGS)
    repositories {
        google()
        mavenCentral()
    }
}

rootProject.name = "Duomu Android"
include(":app")

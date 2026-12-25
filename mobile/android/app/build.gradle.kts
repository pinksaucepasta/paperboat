plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    // The Flutter Gradle Plugin must be applied after the Android and Kotlin Gradle plugins.
    id("dev.flutter.flutter-gradle-plugin")
}

android {
    namespace = "cloud.paperboat.app"
    compileSdk = 36
    ndkVersion = "28.2.13676358"

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    defaultConfig {
        applicationId = "cloud.paperboat.app"
        minSdk = 26
        targetSdk = 36
        versionCode = flutter.versionCode
        versionName = flutter.versionName

        // 64-bit only: the Go core (peer transport) does not build for 32-bit ARM, as pb itself ships no 32-bit
        // build; x86_64 is the emulator. Every native library (Flutter, Go core, terminal) follows this list.
        ndk {
            abiFilters += listOf("arm64-v8a", "x86_64")
        }

        externalNativeBuild {
            cmake {
                abiFilters += listOf("arm64-v8a", "x86_64")
                cppFlags += "-std=c++17 -Wall -Wextra -Werror"
            }
        }
    }

    externalNativeBuild {
        cmake {
            path = file("src/main/cpp/CMakeLists.txt")
            version = "3.22.1"
        }
    }

    packaging {
        jniLibs {
            useLegacyPackaging = false
        }
    }

    buildTypes {
        release {
            // Always the debug key here: release.yml replaces the signature with the release key (mobile/tool/sign-apk.sh),
            // so the key never enters a Gradle build.
            signingConfig = signingConfigs.getByName("debug")
            proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"), "proguard-rules.pro")
        }
    }

    testOptions {
        unitTests {
            isIncludeAndroidResources = true
            isReturnDefaultValues = true
        }
    }
}

kotlin {
    compilerOptions {
        jvmTarget = org.jetbrains.kotlin.gradle.dsl.JvmTarget.JVM_17
    }
}

flutter {
    source = "../.."
}

// The Go core AAR (cloud.paperboat.core) is built by mobile/tool/build-core.sh before Gradle runs (gitignored).
dependencies {
    implementation(files("libs/core.aar"))
    implementation("androidx.core:core-ktx:1.17.0") // FileProvider, ContextCompat
    implementation("androidx.customview:customview:1.1.0") // ExploreByTouchHelper: the terminal's rows for TalkBack
    implementation("org.unifiedpush.android:embedded-fcm-distributor:3.1.0") // a push address without a Firebase project (Wake.kt)
    testImplementation("junit:junit:4.13.2")
    testImplementation("org.robolectric:robolectric:4.16.1")
}

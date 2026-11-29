import java.security.KeyStore
import java.security.cert.X509Certificate
import java.util.Properties

plugins {
    id("com.android.application")
    id("kotlin-android")
    // The Flutter Gradle Plugin must be applied after the Android and Kotlin Gradle plugins.
    id("dev.flutter.flutter-gradle-plugin")
}

val releaseSigningProperties = Properties()
val releaseSigningFile = providers.environmentVariable("FLASHSTEP_SIGNING_PROPERTIES")
    .orNull?.let { rootProject.file(it) } ?: rootProject.file("key.properties")
if (releaseSigningFile.isFile) {
    releaseSigningFile.inputStream().use { releaseSigningProperties.load(it) }
}

val validatePrivateReleaseSigning = tasks.register("validatePrivateReleaseSigning") {
    doLast {
        val required = listOf("storeFile", "storePassword", "keyAlias", "keyPassword")
        if (required.any { releaseSigningProperties.getProperty(it).isNullOrBlank() }) {
            throw GradleException("Release signing requires a private key.properties file with storeFile, storePassword, keyAlias and keyPassword. See INSTALL.md.")
        }
        val signingFile = rootProject.file(releaseSigningProperties.getProperty("storeFile"))
        val alias = releaseSigningProperties.getProperty("keyAlias")
        if (!signingFile.isFile || alias.equals("androiddebugkey", ignoreCase = true)) {
            throw GradleException("Release signing requires an existing dedicated release keystore; the Android debug signer is forbidden.")
        }
        try {
            val store = KeyStore.getInstance(signingFile, releaseSigningProperties.getProperty("storePassword").toCharArray())
            val certificate = store.getCertificate(alias) as? X509Certificate
            if (!store.isKeyEntry(alias) || certificate == null ||
                certificate.subjectX500Principal.name.contains("CN=Android Debug", ignoreCase = true)) {
                throw GradleException("Release signing requires a dedicated release key, not the Android debug signer.")
            }
        } catch (error: GradleException) {
            throw error
        } catch (_: Exception) {
            throw GradleException("The private release keystore could not be opened or its signing alias is invalid.")
        }
    }
}

tasks.configureEach {
    if (name.contains("Release", ignoreCase = true) && name != "validatePrivateReleaseSigning") {
        dependsOn(validatePrivateReleaseSigning)
    }
}

android {
    namespace = "com.example.frontend"
    compileSdk = flutter.compileSdkVersion
    ndkVersion = flutter.ndkVersion

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = JavaVersion.VERSION_17.toString()
    }

    defaultConfig {
        // TODO: Specify your own unique Application ID (https://developer.android.com/studio/build/application-id.html).
        applicationId = "com.example.frontend"
        // You can update the following values to match your application needs.
        // For more information, see: https://flutter.dev/to/review-gradle-config.
        minSdk = flutter.minSdkVersion
        targetSdk = flutter.targetSdkVersion
        versionCode = flutter.versionCode
        versionName = flutter.versionName
    }

    signingConfigs {
        create("privateRelease") {
            storeFile = releaseSigningProperties.getProperty("storeFile")?.let { rootProject.file(it) }
            storePassword = releaseSigningProperties.getProperty("storePassword")
            keyAlias = releaseSigningProperties.getProperty("keyAlias")
            keyPassword = releaseSigningProperties.getProperty("keyPassword")
        }
    }

    buildTypes {
        // Opt-in package isolation for device tests; regular builds keep their ID.
        configureEach {
            val target = providers.gradleProperty("target").orNull.orEmpty().replace('\\', '/')
            val integrationTest = target.split('/').any {
                it == "integration_test" || it.startsWith("flutter_test_listener.")
            }
            val deviceTest = providers.environmentVariable("FLASHSTEP_DEVICE_TEST")
                .orElse(providers.gradleProperty("flashstepDeviceTest"))
            if (name != "release" && (integrationTest || deviceTest.orNull == "true")) {
                applicationIdSuffix = ".uitest"
            }
        }

        release {
            signingConfig = signingConfigs.getByName("privateRelease")
        }
    }
}

flutter {
    source = "../.."
}

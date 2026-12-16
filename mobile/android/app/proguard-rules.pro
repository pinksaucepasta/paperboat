# The Go core calls into these classes through JNI (gomobile's go.Seq proxies), which R8 cannot see.
-keep class go.** { *; }
-keep class cloud.paperboat.core.** { *; }
# The terminal's C++ side calls back into Kotlin by name.
-keepclasseswithmembernames class cloud.paperboat.app.** { native <methods>; }

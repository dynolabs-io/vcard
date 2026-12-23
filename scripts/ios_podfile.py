"""Repairs ios/Podfile, which `expo prebuild` generates, before `pod install`.

Used by .github/workflows/ios.yml, which says why, and by scripts/ios-build.sh.
"""
import re

SNIPPET = """
  installer.pods_project.targets.each do |target|
    target.build_configurations.each do |config|
      config.build_settings['CODE_SIGNING_ALLOWED']  = 'NO'
      config.build_settings['CODE_SIGNING_REQUIRED'] = 'NO'
      config.build_settings['CODE_SIGN_IDENTITY']    = ''
      config.build_settings['EXPANDED_CODE_SIGN_IDENTITY'] = ''
    end
  end
  # Ensure the user project's app target is INSTALLABLE in archives
  # (Xcode 26 default of SKIP_INSTALL=YES leaves Products/Applications empty)
  installer.aggregate_targets.each do |agg|
    agg.user_project.targets.each do |target|
      target.build_configurations.each do |config|
        if config.name == 'Release'
          config.build_settings['SKIP_INSTALL'] = 'NO'
          config.build_settings['INSTALL_PATH'] = '$(LOCAL_APPS_DIR)'
          config.build_settings['DEPLOYMENT_LOCATION'] = 'YES'
        end
      end
    end
    agg.user_project.save
  end
"""

text = open("ios/Podfile").read()
new, n = re.subn(r"(post_install do \|installer\|\s*\n)", lambda m: m.group(1) + SNIPPET, text, count=1)
if n == 0:
    new = text + "\npost_install do |installer|\n" + SNIPPET + "end\n"
open("ios/Podfile", "w").write(new)
print("Podfile patched")

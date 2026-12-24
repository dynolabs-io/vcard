// app.json is the app. This changes it for one way to a phone, when scripts/ios-build.sh asks for it:
//
// INSTALL_WAY=own-account: testers sign the app with a free Apple account of their own. Apple gives
// such an account no Sign in with Apple, so the app neither asks for it nor shows the button.
module.exports = ({ config }) => (process.env.INSTALL_WAY !== 'own-account' ? config : {
  ...config,
  extra: { ...config.extra, appleSignIn: false },
  // Expo asks for the permission whenever expo-apple-authentication is installed, whatever app.json
  // says. What stands here runs after everything that the packages add.
  mods: {
    ios: {
      entitlements: async props => {
        delete props.modResults['com.apple.developer.applesignin'];
        return props;
      },
    },
  },
});

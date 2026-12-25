// baton_settings_update gives the Settings window what to show: app.SettingsTabs as JSON.
void baton_settings_update(const void *json, int len);

// baton_settings_show opens the window or brings it to the front.
void baton_settings_show(void);

// baton_settings_on_reopen makes opening the app again open the window.
void baton_settings_on_reopen(void);

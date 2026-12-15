#ifndef YOGOD_TRAY_DARWIN_H
#define YOGOD_TRAY_DARWIN_H

int yogod_tray_is_main_thread(void);
// 建菜单栏图标并跑 Cocoa 主循环，直到 yogod_tray_quit。只能在主线程调用。
void yogod_tray_run(const char *icon_path, const char *tip);
// 只在菜单重建回调（yogodTrayBuild）里调用。
void yogod_tray_add(int tag, const char *label, int checked, int disabled, int separator);
// 让 yogod_tray_run 返回。任意线程可调。
void yogod_tray_quit(void);

#endif

#ifndef YOGOD_ACTIVATE_DARWIN_H
#define YOGOD_ACTIVATE_DARWIN_H

// 把一个正在运行的应用连同全部窗口切到前台。返回 1 成功，0 没在运行，-1 系统拒绝。
int yogod_activate_app(const char *bundle_id);

#endif

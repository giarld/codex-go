#import <AppKit/AppKit.h>
#import <UniformTypeIdentifiers/UniformTypeIdentifiers.h>

static int showWarning(NSString *title, NSString *message) {
    NSAlert *alert = [[NSAlert alloc] init];
    alert.alertStyle = NSAlertStyleWarning;
    alert.messageText = title;
    alert.informativeText = message;
    [alert runModal];
    return 1;
}

int main(void) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp activateIgnoringOtherApps:YES];

        NSOpenPanel *panel = [NSOpenPanel openPanel];
        panel.message = @"请选择已安装的 codex-go.app。";
        panel.prompt = @"继续";
        panel.directoryURL = [NSURL fileURLWithPath:@"/Applications" isDirectory:YES];
        panel.allowedContentTypes = @[UTTypeApplicationBundle];
        panel.resolvesAliases = NO;
        if ([panel runModal] != NSModalResponseOK) return 0;

        NSURL *app = panel.URL;
        NSBundle *bundle = [NSBundle bundleWithURL:app];
        NSNumber *link = nil;
        if (![app getResourceValue:&link forKey:NSURLIsSymbolicLinkKey error:NULL] ||
            link.boolValue || ![bundle.bundleIdentifier isEqualToString:@"local.codex-go.launcher"]) {
            return showWarning(@"无法识别 codex-go 应用", @"请选择已安装的应用本体。未移除任何文件。");
        }
        NSURL *helper = [app URLByAppendingPathComponent:@"Contents/Helpers/Gateway.app"];
        for (NSRunningApplication *process in NSWorkspace.sharedWorkspace.runningApplications) {
            NSString *path = process.bundleURL.URLByResolvingSymlinksInPath.path;
            if ([path isEqualToString:app.URLByResolvingSymlinksInPath.path] ||
                [path isEqualToString:helper.URLByResolvingSymlinksInPath.path]) {
                return showWarning(@"codex-go 仍在运行", @"请先在管理台恢复官方直连、关闭跟随系统启动并停止网关，再重新卸载。");
            }
        }

        NSAlert *confirm = [[NSAlert alloc] init];
        confirm.messageText = @"将所选的 codex-go 移到废纸篓？";
        confirm.informativeText = [NSString stringWithFormat:
            @"%@\n\n请先恢复官方直连、关闭跟随系统启动并停止网关。卸载会保留配置、备份和钥匙串项目。", app.path];
        [confirm addButtonWithTitle:@"取消"];
        [confirm addButtonWithTitle:@"移到废纸篓"];
        if ([confirm runModal] != NSAlertSecondButtonReturn) return 0;

        NSError *error = nil;
        if (![NSFileManager.defaultManager trashItemAtURL:app resultingItemURL:NULL error:&error]) {
            return showWarning(@"无法移到废纸篓", error.localizedDescription);
        }
    }
    return 0;
}

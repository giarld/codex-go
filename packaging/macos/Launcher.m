#import <AppKit/AppKit.h>

// Finder starts a short-lived launcher. The CLI owns instance verification,
// browser tickets and the detached gateway, just as it does in Terminal.
int main(void) {
    @autoreleasepool {
        NSURL *dir = [NSBundle.mainBundle.bundleURL URLByAppendingPathComponent:@"Contents/Helpers/Gateway.app/Contents/MacOS"];
        NSTask *task = [[NSTask alloc] init];
        task.executableURL = [dir URLByAppendingPathComponent:@"codex-go"];
        task.arguments = @[@"web"];
        task.standardOutput = NSFileHandle.fileHandleWithNullDevice;
        NSPipe *diagnostics = [NSPipe pipe];
        task.standardError = diagnostics;

        NSError *error = nil;
        NSString *detail;
        if ([task launchAndReturnError:&error]) {
            NSData *data = [diagnostics.fileHandleForReading readDataToEndOfFile];
            [task waitUntilExit];
            if (task.terminationStatus == 0) return 0;
            detail = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
        } else {
            detail = error.localizedDescription;
        }

        [NSApplication sharedApplication];
        NSAlert *alert = [[NSAlert alloc] init];
        alert.alertStyle = NSAlertStyleWarning;
        alert.messageText = @"无法打开 codex-go 管理台";
        alert.informativeText = detail.length ? detail : @"请在终端运行 codex-go web --foreground 查看原因。";
        [alert addButtonWithTitle:@"关闭"];
        [alert addButtonWithTitle:@"显示命令行程序"];
        if ([alert runModal] == NSAlertSecondButtonReturn) {
            [NSWorkspace.sharedWorkspace activateFileViewerSelectingURLs:@[task.executableURL]];
        }
        return 1;
    }
}

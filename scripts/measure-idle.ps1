# Run with PowerShell 7. Test data goes to a fresh temporary directory.
param([ValidateRange(5,3600)][int]$Seconds=60,[switch]$Web)
$ErrorActionPreference='Stop'
$exe=(Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..\bin\codex-go.exe')).Path
$dir=[IO.Directory]::CreateTempSubdirectory('codex-go-idle-').FullName
$portProbe=[Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback,0)
$portProbe.Start()
$port=$portProbe.LocalEndpoint.Port
$portProbe.Stop()
$cfg=@"
[server]
host="127.0.0.1"
port=$port
[providers.mock]
enabled=true
name="Local mock"
type="openai-responses"
api_key_env="IDLE_MOCK_KEY"
allow_loopback=true
allow_http=true
base_url="http://127.0.0.1:1/v1"
[[providers.mock.models]]
enabled=true
id="example"
"@
[IO.File]::WriteAllText((Join-Path $dir 'config.toml'),$cfg,[Text.UTF8Encoding]::new($false))
$key=[Guid]::NewGuid().ToString('N')
$adminKey=[Guid]::NewGuid().ToString('N')
function Invoke-MeasureClient([string]$Command) {
    $info=[Diagnostics.ProcessStartInfo]::new($exe,"$Command --json")
    $info.UseShellExecute=$false
    $info.CreateNoWindow=$true
    $info.WindowStyle='Hidden'
    $info.RedirectStandardOutput=$true
    $info.StandardOutputEncoding=[Text.Encoding]::UTF8
    $info.Environment['CODEX_GO_HOME']=$dir
    $info.Environment['CODEX_HOME']=(Join-Path $dir 'mock-native-home')
    $info.Environment['CODEX_GO_TOKEN']=$key
    $info.Environment['CODEX_GO_ADMIN_TOKEN']=$adminKey
    $info.Environment['IDLE_MOCK_KEY']='mock-not-a-real-key'
    return [Diagnostics.Process]::Start($info)
}
$proc=if($Web){Invoke-MeasureClient 'web --foreground'}else{Invoke-MeasureClient 'start --api'}
try {
    $status=$proc.StandardOutput.ReadLine()|ConvertFrom-Json
    if($Web){
        $base="http://127.0.0.1:$port"
        $headers=@{'X-Codex-Go'='admin';Origin=$base}
        $login=Invoke-RestMethod -NoProxy -Uri "$base/admin/api/login" -Method Post -ContentType application/json -Headers $headers -Body (@{Ticket=$status.url.Split('#')[1]}|ConvertTo-Json)
        $headers['X-Session']=$login.session
    }elseif ($status.status -ne 'running') {throw '启动失败'}
    Start-Sleep -Seconds 2
    $proc.Refresh()
    $cpuBefore=$proc.TotalProcessorTime.TotalMilliseconds
    $rssSample=@()
    $timer=[Diagnostics.Stopwatch]::StartNew()
    while($timer.Elapsed.TotalSeconds -lt $Seconds){
        Start-Sleep -Milliseconds 1000
        $proc.Refresh()
        if($proc.HasExited){throw '提前退出'}
        $rssSample+=$proc.WorkingSet64
    }
    $timer.Stop()
    $cpuDelta=$proc.TotalProcessorTime.TotalMilliseconds-$cpuBefore
    $children=@(Get-CimInstance Win32_Process -Filter "ParentProcessId = $($proc.Id)" | Select-Object Name,ProcessId,CreationDate)
    if($Web){
        $result=Invoke-RestMethod -NoProxy -Uri "$base/admin/api/state" -Method Post -ContentType application/json -Headers $headers -Body '{}'
        $requests=$result.stats.mock.requests
    }else{
        $stats=Invoke-MeasureClient 'stats'
        $result=$stats.StandardOutput.ReadToEnd()|ConvertFrom-Json
        $stats.WaitForExit()
        if($stats.ExitCode -ne 0){throw '无法读取统计'}
        $requests=$result.providers.mock.requests
    }
    [ordered]@{
        elapsed_s=$timer.Elapsed.TotalSeconds
        samples=$rssSample.Count
        cpu_ms=$cpuDelta
        cpu_single_core_percent=100*$cpuDelta/$timer.Elapsed.TotalMilliseconds
        working_set_mean_bytes=($rssSample|Measure-Object -Average).Average
        working_set_max_bytes=($rssSample|Measure-Object -Maximum).Maximum
        private_bytes=$proc.PrivateMemorySize64
        children_at_end=$children.Count
        child_processes=$children
        proxy_requests=$requests
        exe_bytes=(Get-Item -LiteralPath $exe).Length
    } | ConvertTo-Json
} finally {
    if(!$proc.HasExited){
        if($Web){
            Invoke-RestMethod -NoProxy -Uri "$base/admin/api/stop" -Method Post -ContentType application/json -Headers $headers -Body '{"Confirm":true}'|Out-Null
        }else{
            $stop=Invoke-MeasureClient 'stop'
            $stop.WaitForExit()
        }
        if(!$proc.WaitForExit(12000)){$proc.Kill()}
    }
    Remove-Item -LiteralPath (Join-Path $dir 'config.toml')
    [IO.Directory]::Delete($dir)
}
